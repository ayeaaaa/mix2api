package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/platform/keys"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

// keyEntryContextKey stores the matched API-key row for downstream binding and
// usage attribution. Panel sessions deliberately leave it empty.
type keyEntryContextKey struct{}

func withKeyEntry(ctx context.Context, entry *keys.Entry) context.Context {
	if entry == nil {
		return ctx
	}
	return context.WithValue(ctx, keyEntryContextKey{}, entry)
}

// KeyEntryFromContext returns the API key that authenticated r, or nil.
func KeyEntryFromContext(r *http.Request) *keys.Entry {
	if r == nil {
		return nil
	}
	entry, _ := r.Context().Value(keyEntryContextKey{}).(*keys.Entry)
	return entry
}

// keyAllowedAccounts returns the key's account allow-list, or nil when the
// request is unrestricted (panel session, no key, or no account refs).
func keyAllowedAccounts(r *http.Request) []string {
	entry := KeyEntryFromContext(r)
	if entry == nil || len(entry.Accounts) == 0 {
		return nil
	}
	return append([]string(nil), entry.Accounts...)
}

// keyAllowedModels mirrors keyAllowedAccounts for the model allow-list.
func keyAllowedModels(r *http.Request) []string {
	entry := KeyEntryFromContext(r)
	if entry == nil || len(entry.Models) == 0 {
		return nil
	}
	return append([]string(nil), entry.Models...)
}

// requireKeyAuth is the platform key/panel gate. A valid panel session unlocks
// generic API routes; otherwise an enabled key is matched and its concurrency
// lease is held for the whole request including SSE. auth_disabled=true skips
// only the key requirement.
func (s *Server) requireKeyAuth(next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.sessions != nil && s.sessions.Valid(panelSessionToken(r)) {
			next.ServeHTTP(w, r)
			return
		}
		entries, err := s.keyStore.List(false)
		if err != nil {
			writeV1Error(w, http.StatusInternalServerError, "server_error", "api key store unavailable")
			return
		}
		supplied := apiKeyFromRequest(r)
		entry, ok := keys.Match(entries, supplied)
		if !ok {
			if !hasEnabledKeys(entries) && s.staticAPIKeyPasses(r) {
				launcher := &keys.Entry{
					ID: "launcher", Name: "启动参数", Key: supplied,
					Enabled: true,
				}
				next.ServeHTTP(w, r.WithContext(withKeyEntry(r.Context(), launcher)))
				return
			}
			if !s.keyStore.AuthRequired() {
				next.ServeHTTP(w, r)
				return
			}
			writeV1Error(w, http.StatusUnauthorized, "invalid_request_error", "invalid api key")
			return
		}
		if failure := s.keyDailyTokenFailure(r, entry); failure != nil {
			writeKeyDailyLimitFailure(w, r, failure)
			return
		}
		if failure := s.keyCreditFailure(r, entry); failure != nil {
			writeKeyCreditLimitFailure(w, r, failure)
			return
		}
		release, acquired := s.keyLimiter.AcquireWait(r.Context(), entry.ID, entry.ConcurrencyLimit, keySlotWait())
		if !acquired {
			name := strings.TrimSpace(entry.Name)
			if name == "" {
				name = entry.ID
			}
			limit := entry.ConcurrencyLimit
			message := "Rate limit reached: API key '" + name + "' reached its concurrency limit (" +
				strconv.Itoa(limit) + " in flight); retry shortly"
			reset := time.Now().Add(2 * time.Second)
			writeV1ErrorWithRetry(w, http.StatusTooManyRequests, "rate_limit_error", message, 2*time.Second, reset)
			return
		}
		defer release()
		next.ServeHTTP(w, r.WithContext(withKeyEntry(r.Context(), entry)))
	})
}

// keyDailyTokenFailure enforces a key's local-day token budget before it
// occupies a concurrency slot. A failed usage read fails open: the limit is a
// guardrail, not an authentication check.
func (s *Server) keyDailyTokenFailure(r *http.Request, entry *keys.Entry) *apiFailure {
	if s == nil || s.usage == nil || entry == nil || entry.DailyTokenLimit <= 0 {
		return nil
	}
	used, err := s.usage.KeyTokensToday(r.Context(), entry.ID)
	if err != nil {
		return nil
	}
	limit := entry.DailyTokenLimit * 1_000_000
	if used < limit {
		return nil
	}
	name := strings.TrimSpace(entry.Name)
	if name == "" {
		name = entry.ID
	}
	message := "API key '" + name + "' reached its daily token limit (" +
		strconv.FormatInt(entry.DailyTokenLimit, 10) + "M); it resets at local midnight"
	return &apiFailure{Status: http.StatusForbidden, Type: "permission_error", Message: message}
}

// keyCreditFailure enforces a key's cumulative credit budget before it
// occupies a concurrency slot. Usage read failures fail open, matching the
// daily-token guard: this is a budget guardrail, not authentication.
func (s *Server) keyCreditFailure(r *http.Request, entry *keys.Entry) *apiFailure {
	if s == nil || s.usage == nil || entry == nil || entry.CreditLimit <= 0 {
		return nil
	}
	used, err := s.usage.KeyCredits(r.Context(), entry.ID)
	if err != nil {
		return nil
	}
	if used < entry.CreditLimit {
		return nil
	}
	name := strings.TrimSpace(entry.Name)
	if name == "" {
		name = entry.ID
	}
	limit := strconv.FormatFloat(entry.CreditLimit, 'f', -1, 64)
	spent := strconv.FormatFloat(used, 'f', 2, 64)
	message := "API key '" + name + "' reached its cumulative credit limit (" + limit +
		" credits; used " + spent + "); top up or raise the limit"
	return &apiFailure{Status: http.StatusForbidden, Type: "permission_error", Message: message}
}

func writeKeyCreditLimitFailure(w http.ResponseWriter, r *http.Request, failure *apiFailure) {
	if r != nil && r.URL.Path == "/v1/messages" {
		writeAnthropicError(w, failure.Status, failure.Message, "permission_error", time.Time{})
		return
	}
	writeV1Error(w, failure.Status, failure.Type, failure.Message)
}

func writeKeyDailyLimitFailure(w http.ResponseWriter, r *http.Request, failure *apiFailure) {
	reset := nextLocalMidnight()
	if r != nil && r.URL.Path == "/v1/messages" {
		writeAnthropicError(w, failure.Status, failure.Message, "permission_error", reset)
		return
	}
	writeV1ErrorWithRetry(w, failure.Status, failure.Type, failure.Message, time.Until(reset), reset)
}

func keySlotWait() time.Duration {
	const defaultWait = 30 * time.Second
	raw := strings.TrimSpace(os.Getenv("WB_CHAT_SLOT_WAIT"))
	if raw == "" {
		return defaultWait
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 0 {
		return defaultWait
	}
	return time.Duration(seconds) * time.Second
}

func nextLocalMidnight() time.Time {
	now := time.Now()
	return time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
}

func panelSessionToken(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.Header.Get("X-Panel-Token"))
}

func hasEnabledKeys(entries []keys.Entry) bool {
	for _, entry := range entries {
		if entry.Enabled && entry.DeletedAt == "" && entry.Key != "" {
			return true
		}
	}
	return false
}

// staticAPIKeyPasses matches the configured legacy launcher key directly. The
// panel-managed key list stays authoritative when it has any enabled entry, so
// v1's "panel lock-down wins" rule is preserved. The synthetic launcher entry
// is context-only; it is never written to settings.json. When only the opaque
// APIKeyAuth seam is configured (embedders/tests), it is probed without writing
// its rejection to the real response.
func (s *Server) staticAPIKeyPasses(r *http.Request) bool {
	if s == nil {
		return false
	}
	if configured := strings.TrimSpace(s.opts.StaticAPIKey); configured != "" {
		return constantTimeTokenEqual(apiKeyFromRequest(r), configured)
	}
	if s.opts.APIKeyAuth == nil {
		return false
	}
	passed := false
	authorized := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		passed = true
	})
	probe := &authProbe{header: make(http.Header)}
	s.opts.APIKeyAuth(authorized).ServeHTTP(probe, r)
	return passed
}

// keyModelFailureForRef enforces a key's model allow-list over both the
// canonical requested ID and the bare upstream ID, so allow-lists written
// either way keep matching a qualified request. Unrestricted keys are a no-op.
func (s *Server) keyModelFailureForRef(r *http.Request, ref modelRef) *apiFailure {
	entry := KeyEntryFromContext(r)
	allowed := []string{ref.Canonical, ref.Upstream}
	if strings.TrimSpace(ref.Client) != "" {
		allowed = append(allowed, ref.Client)
	}
	if entry == nil || keys.AllowsModelAny(*entry, allowed...) {
		return nil
	}
	// Error text uses the client's original spelling when it survives the
	// parse, not the lower-cased canonical exit prefix.
	asked := strings.TrimSpace(ref.Raw)
	if asked == "" {
		asked = ref.Requested()
	}
	return modelAllowListFailure(*entry, asked)
}

func modelAllowListFailure(entry keys.Entry, model string) *apiFailure {
	name := strings.TrimSpace(entry.Name)
	if name == "" {
		name = "未命名"
	}
	allowed := strings.Join(entry.Models, "、")
	if allowed == "" {
		allowed = "-"
	}
	asked := strings.TrimSpace(model)
	if asked == "" {
		asked = "(未指定模型)"
	}
	message := "API Key「" + name + "」的模型限制不允許 " + asked + "。該 Key 目前允許：" + allowed +
		"。請在看板「設置」頁修改這個 Key 的模型限制，或改用允許該模型的 Key。"
	return localFailure(http.StatusBadRequest, message)
}

// is accepted in X-Panel-Token or Authorization: Bearer; it is never stored in
// a cookie. Unsafe methods also reject cross-site Origin/Sec-Fetch-Site values
// so a browser page on another origin cannot drive panel mutations when the
// deployment relies only on the header token.
func RequirePanelAuth(token string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if next == nil {
			next = http.NotFoundHandler()
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !safePanelOrigin(r) {
				writeV1Error(w, http.StatusForbidden, "invalid_request_error", "cross-origin panel request rejected")
				return
			}
			supplied := panelTokenFromRequest(r)
			if !constantTimeTokenEqual(supplied, token) {
				writeV1Error(w, http.StatusUnauthorized, "invalid_request_error", "panel password required")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireAPIKeyAuth returns the default API-key middleware. It accepts the
// spellings v1 clients actually send: Authorization (with or without Bearer),
// x-api-key/api-key/x-auth-token, and the query fallbacks used by the panel.
func RequireAPIKeyAuth(key string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if next == nil {
			next = http.NotFoundHandler()
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !constantTimeTokenEqual(apiKeyFromRequest(r), key) {
				writeV1Error(w, http.StatusUnauthorized, "invalid_request_error", "invalid api key")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// constantTimeTokenEqual compares credentials without data-dependent early
// exits. Empty configured tokens never match: fail closed.
func constantTimeTokenEqual(supplied, configured string) bool {
	if configured == "" {
		return false
	}
	supplied = strings.TrimSpace(supplied)
	configured = strings.TrimSpace(configured)
	suppliedHash := sha256.Sum256([]byte(supplied))
	configuredHash := sha256.Sum256([]byte(configured))
	return subtle.ConstantTimeCompare(suppliedHash[:], configuredHash[:]) == 1
}

func bearerToken(header string) string {
	header = strings.TrimSpace(header)
	if header == "" {
		return ""
	}
	scheme, value, found := strings.Cut(header, " ")
	if found && strings.EqualFold(scheme, "bearer") {
		header = strings.TrimSpace(value)
	}
	if len(header) >= 2 && header[0] == header[len(header)-1] &&
		(header[0] == '"' || header[0] == '\'') {
		header = strings.TrimSpace(header[1 : len(header)-1])
	}
	return header
}

func panelTokenFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if token := strings.TrimSpace(r.Header.Get("X-Panel-Token")); token != "" {
		return token
	}
	return bearerToken(r.Header.Get("Authorization"))
}

func apiKeyFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if token := bearerToken(r.Header.Get("Authorization")); token != "" {
		return token
	}
	for _, name := range []string{"X-API-Key", "Api-Key", "X-Auth-Token"} {
		if token := strings.TrimSpace(r.Header.Get(name)); token != "" {
			return token
		}
	}
	query := r.URL.Query()
	for _, name := range []string{"key", "api_key", "api-key"} {
		if token := strings.TrimSpace(query.Get(name)); token != "" {
			return token
		}
	}
	return ""
}

// safePanelOrigin rejects obvious cross-site panel mutations. Request without
// an Origin header (CLI, server-to-server) are allowed; only a present and
// foreign Origin or an explicit cross-site Sec-Fetch-Site is rejected.
func safePanelOrigin(r *http.Request) bool {
	if r == nil {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site == "cross-site" {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return false
	}
	requestHost := strings.TrimSpace(r.Host)
	if requestHost == "" {
		return false
	}
	return strings.EqualFold(parsed.Host, requestHost)
}

// panelProtectedPrefixes derives the top-level path groups owned by routes
// declared AuthPanel. Task 13's review contract requires the whole provider
// subtree (including unknown paths) to sit behind panel authentication, not
// only the exact routes the provider declared.
func panelProtectedPrefixes(list []providers.Provider) []string {
	if len(list) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	for _, provider := range list {
		if provider == nil {
			continue
		}
		for _, route := range provider.Routes() {
			if route.Auth != providers.AuthPanel {
				continue
			}
			path := strings.TrimSpace(route.Path)
			if path == "" {
				continue
			}
			path = "/" + strings.TrimLeft(path, "/")
			segment := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 2)[0]
			if segment == "" {
				continue
			}
			seen["/"+segment] = true
		}
	}
	prefixes := make([]string, 0, len(seen))
	for prefix := range seen {
		prefixes = append(prefixes, prefix)
	}
	sort.Strings(prefixes)
	return prefixes
}

func panelPathMatches(path, prefix string) bool {
	if path == prefix {
		return true
	}
	return strings.HasPrefix(path, prefix+"/")
}

func matchesPanelPrefix(path string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if panelPathMatches(path, prefix) {
			return true
		}
	}
	return false
}

// wrapPanelAuth protects every AuthPanel route and its top-level subtree. A nil
// middleware fails closed: the AuthPanel metadata is not a request to skip
// authentication, and an unconfigured platform must not expose the panel.
func wrapPanelAuth(base http.Handler, prefixes []string, middleware func(http.Handler) http.Handler) http.Handler {
	if base == nil {
		base = http.NotFoundHandler()
	}
	if len(prefixes) == 0 {
		return base
	}
	guarded := middleware
	if guarded == nil {
		guarded = RequirePanelAuth("")
	}
	protected := guarded(base)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The standalone agent configurator is public source code by design:
		// the remote machines that need it cannot pass the loopback gate.
		if r.URL.Path == "/agents/cli" {
			base.ServeHTTP(w, r)
			return
		}
		if matchesPanelPrefix(r.URL.Path, prefixes) {
			protected.ServeHTTP(w, r)
			return
		}
		base.ServeHTTP(w, r)
	})
}
