package workbuddy

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/reasoningrules"
	"github.com/ayeaaaa/mix2api-v2/internal/core/transport"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
	"github.com/ayeaaaa/mix2api-v2/internal/providers/settingflags"
)

const (
	// chatPath is v1's CHAT_PATH: the upstream only ever speaks streaming
	// OpenAI-compatible SSE here. The generic API aggregates it for callers
	// that asked for a non-streaming response.
	chatPath = "/v2/chat/completions"

	defaultChatSystemPrompt = "You are a helpful assistant."

	// maxChatErrorBody bounds upstream error reads so a broken/WAF HTML page
	// cannot grow memory without limit.
	maxChatErrorBody = 64 << 10

	// chatDefaultHeaderTimeout and chatDefaultIdleTimeout mirror v1's effective
	// upstream defaults. Config supplies the live values.
	chatDefaultHeaderTimeout = 120 * time.Second
	chatDefaultIdleTimeout   = 300 * time.Second

	// accountRateCooldown is v1's first credential-level soft 429 tier. Model
	// windows start shorter (60s) and extend to the upstream reset clock.
	accountRateCooldown = 600 * time.Second
	modelRateCooldown   = 60 * time.Second

	// vscodeDeviceTokenError mirrors the official extension's failure state:
	// a non-enterprise VSCode account always sends token or this placeholder.
	vscodeDeviceTokenError = "sdk_not_initialized"

	// cliCacheRetention mirrors the official CLI's resolveCacheRetention.
	cliCacheRetention = "long"
)

var (
	// cliBodyDropFields are the Responses API/client metadata fields the
	// official CLI never sends.
	cliBodyDropFields = []string{"metadata", "conversation_id", "previous_response_id"}

	chatResetAtPatternEnglish = regexp.MustCompile(`(?i)(?:reset at|将在)\s*(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2})`)
	chatResetAtPatternBare    = regexp.MustCompile(`(\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2})\s*UTC[+-]\d{1,2}`)
	chatResetOffsetPattern    = regexp.MustCompile(`(?i)UTC([+-]\d{1,2})(?::?(\d{2}))?`)

	chatToolNamePattern      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	chatUnicodeEscapePattern = regexp.MustCompile(`\\u([0-9a-fA-F]{4})`)

	accountScopePhrases = []string{
		"account-level", "account level", "account-wide", "account scope",
		"account quota", "account rate limit", "account limit",
		"per account", "per-account", "this account", "your account",
		"the account", "an account",
		"credential-level", "credential level", "credential scope",
		"credential limit", "per credential", "this credential",
		"the credential", "your credential",
		"账号级", "账户级", "该账号", "此账号", "该账户", "此账户",
		"账号限流", "账户限流", "凭证级", "该凭证",
	}

	restrictionPhrases = []string{
		"account has been restricted", "account is restricted",
		"账号存在异常行为", "已被限制使用", "账号被限制",
	}
)

// SetPeer wires the sibling WorkBuddy provider used for the opt-in
// international→China fallback. app composition calls this after constructing
// both realm instances (Task 11). The fallback remains disabled unless the
// intl realm's live auto_switch_product setting is true.
//
// SetTwin is the admin-surface alias: the intl instance owns the unqualified
// legacy routes and delegates realm=cn requests to this same peer.
func (p *Provider) SetPeer(peer *Provider) {
	if p == nil {
		return
	}
	if peer == p {
		peer = nil
	}
	p.mu.Lock()
	p.peer = peer
	p.mu.Unlock()
}

// SetTwin is the admin-route name for SetPeer. It wires the sibling realm used
// by route/health/overview delegation and by scheduled jobs. Calling it is
// idempotent and safe with a nil peer (which disconnects the sibling).
func (p *Provider) SetTwin(peer *Provider) {
	p.SetPeer(peer)
}

// Peer returns the provider wired by SetPeer, if any.
func (p *Provider) Peer() *Provider {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.peer
}

// SetRaccoonFallback wires the opt-in Raccoon provider for a chain entry named
// "raccoon". A nil provider disconnects it; the chain stays off by default.
func (p *Provider) SetRaccoonFallback(target providers.Provider) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.raccoonFallback = target
	p.mu.Unlock()
}

func (p *Provider) raccoonFallbackTarget() providers.ExitFallbackProvider {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	target := p.raccoonFallback
	p.mu.RUnlock()
	if target == nil {
		return nil
	}
	hook, _ := target.(providers.ExitFallbackProvider)
	return hook
}

// OpenChat starts one WorkBuddy chat completion. The upstream is always asked
// for SSE; non-streaming clients are aggregated by the generic API.
func (p *Provider) OpenChat(ctx context.Context, req providers.ChatRequest) (providers.ChatStream, error) {
	if p == nil {
		return nil, newAPIError(KindUnavailable, http.StatusServiceUnavailable, "WorkBuddy provider is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cfg := p.refreshChatConfig()
	if !cfg.Enabled {
		return nil, newAPIError(KindInvalid, http.StatusBadRequest, "WorkBuddy provider is disabled")
	}
	return p.openChatAdmitted(ctx, req, cfg, true)
}

// openChatAdmitted acquires one process-wide chat permit before opening the
// upstream stream and transfers ownership of that permit to the returned
// stream. Every error path releases it. The fallback path reuses this same
// permit and calls peer.openChat directly, so intl→cn cannot consume two slots.
func (p *Provider) openChatAdmitted(
	ctx context.Context,
	req providers.ChatRequest,
	cfg Config,
	allowFallback bool,
) (providers.ChatStream, error) {
	admission := p.currentAdmission()
	if admission == nil {
		return nil, newAPIError(KindUnavailable, http.StatusServiceUnavailable, "WorkBuddy chat admission is unavailable")
	}
	// A live panel edit may raise the shared ceiling. Growth wakes waiters;
	// shrink is ignored by the limiter.
	admission.SetLimit(cfg.MaxConcurrent)
	if err := admission.Acquire(ctx); err != nil {
		if errors.Is(err, ErrAdmissionBusy) {
			return nil, poolBusyError(fmt.Sprintf(
				"gateway is at its concurrent chat limit (%d in flight); retry shortly", admission.Limit()))
		}
		return nil, err
	}
	stream, err := p.openChat(ctx, req, cfg, allowFallback)
	if err != nil {
		admission.Release()
		return nil, err
	}
	if stream == nil {
		admission.Release()
		return nil, nil
	}
	return newAdmittedChatStream(stream, admission.Release), nil
}

// refreshChatConfig reloads this realm's shared settings when the file changed
// so panel edits (timeouts, auto-switch, concurrency) apply without a restart,
// while unchanged turns reuse the parsed cache.
func (p *Provider) refreshChatConfig() Config {
	if p == nil {
		return Config{}
	}
	cfg := p.configForRealm()
	p.mu.Lock()
	p.cfg = cfg
	p.mu.Unlock()
	if pool := p.Pool(); pool != nil {
		pool.SetConfig(cfg)
	}
	return cfg
}

// excludeFreeAccounts returns a copy of exclude with every free account added.
// It is used for one paid-first selection attempt; if that attempt has no
// candidate, the caller retries with the original exclude set, so a request is
// never stranded when the only paid account is unusable.
func excludeFreeAccounts(accounts []*Account, exclude map[string]bool) map[string]bool {
	out := make(map[string]bool, len(exclude)+len(accounts))
	for uid, value := range exclude {
		out[uid] = value
	}
	for _, account := range accounts {
		if account == nil || account.IsPaidUser() {
			continue
		}
		if uid := accountUID(account); uid != "" {
			out[uid] = true
		}
	}
	return out
}

func (p *Provider) openChat(
	ctx context.Context,
	req providers.ChatRequest,
	cfg Config,
	allowFallback bool,
) (providers.ChatStream, error) {
	return p.openChatDepth(ctx, req, cfg, allowFallback, 0, nil)
}

func (p *Provider) openChatDepth(
	ctx context.Context,
	req providers.ChatRequest,
	cfg Config,
	allowFallback bool,
	depth int,
	visited map[string]bool,
) (providers.ChatStream, error) {
	pool := p.Pool()
	if pool == nil {
		return nil, newAPIError(KindUnavailable, http.StatusServiceUnavailable, "WorkBuddy account pool is unavailable")
	}

	originalRequest := req
	baseBody, model, err := p.buildChatBody(req)
	if err != nil {
		return nil, err
	}
	settings := p.settingsSnapshot()
	egressBackoff := settingflags.DefaultFalse(settings, "egress_backoff_enabled")
	freeModelCreditFallback := settingflags.DefaultFalse(settings, "free_model_credit_fallback")
	affinityOptions := providers.LoadAffinityOptions(settings).ForProvider("workbuddy")
	pool.SetEgressBackoff(egressBackoff)
	route := providers.ResolveAffinityForBody(req, baseBody, affinityOptions)
	req.SessionKey = route.Key
	turnRequestID := newTurnRequestID()
	vscodeConversationID := newMessageID()
	promptMode := promptModeFromSettings(settings)
	rescueCacheKey := ""
	if promptMode != "custom" {
		messages, _ := baseBody["messages"].([]any)
		rescueCacheKey = rescueKey(p.realm, model, promptMode, messages, baseBody["tools"])
	}

	accounts := pool.Accounts()
	attemptLimit := len(accounts) + 1
	if attemptLimit < 2 {
		attemptLimit = 2
	}
	blocked := blockedAccounts(accounts, req.AllowedAccounts)
	authorized := []string{}
	for _, a := range accounts {
		if !blocked[a.UID()] {
			authorized = append(authorized, a.UID())
		}
	}
	policy := route.Policy(authorized, p.realm, p.resolveIntlModelAlias(model), affinityOptions, len(accounts))
	if policy.Sticky {
		route.Rotate = false
		route.Mode = "prefix"
	}
	exclude := cloneExclude(blocked)
	refreshed := make(map[string]bool)
	finish := func(account *Account, stream *chatStream) (providers.ChatStream, error) {
		if egressBackoff {
			transport.NoteEgressSuccess(account.ProxyURL())
		}
		stream.affinity = route.Diagnostics(policy, account.UID())
		_ = pool.NoteSuccess(account, model)
		if !route.Rotate {
			pool.BindSession(req.SessionKey, account.UID())
		}
		return p.wrapChatRetryStream(
			ctx, cfg, req, model, stream, account, route, policy, blocked,
			turnRequestID, vscodeConversationID, refreshed,
		), nil
	}
	var lastErr error
	var bestRate *APIError
	sawQuotaCap := false
	sawTransient := false
	retriedTransient := false
	preferPaid := false
	restrictedRotations := 0
	trialAttempted := map[string]bool{}

	for attempt := 0; attempt < attemptLimit; attempt++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		pickExclude := exclude
		if preferPaid {
			pickExclude = excludeFreeAccounts(accounts, exclude)
		}
		account, pickErr := pool.Pick(model, req.SessionKey, pickExclude, policy)
		if pickErr != nil && preferPaid {
			// No usable paid account: fail open to the normal candidate set.
			account, pickErr = pool.Pick(model, req.SessionKey, exclude, policy)
		}
		if pickErr != nil {
			// v1 clears the tried set once after a transient/network failure so
			// a one-account pool gets a real second upstream attempt instead of
			// failing on the first hiccup. 429s are windows, not transport
			// blips, and intentionally do not reset the rotation.
			if sawTransient && !retriedTransient {
				retriedTransient = true
				exclude = cloneExclude(blocked)
				attemptLimit += len(accounts) + 1
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(20 * time.Millisecond):
				}
				continue
			}
			if wait, reason, poolBusy := pool.AdmissionWait(model, nil); wait > 0 {
				var rateErr *APIError
				if poolBusy {
					rateErr = poolBusyError(reason)
				} else {
					rateErr = rateAdmissionError(reason, wait)
				}
				lastErr = rateErr
				bestRate = shorterRateError(bestRate, rateErr)
			}
			break
		}

		uid := strings.TrimSpace(account.UID())
		if uid == "" {
			exclude[""] = true
			continue
		}
		if !pool.Acquire(account) {
			exclude[uid] = true
			continue
		}

		if tokenErr := p.EnsureToken(ctx, account); tokenErr != nil {
			pool.Release(account)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			currentUID := strings.TrimSpace(account.UID())
			if currentUID == "" {
				currentUID = uid
			}
			exclude[currentUID] = true
			lastErr = tokenErr
			continue
		}

		// A cached rescue stage means this fingerprint needed a rewrite
		// recently: try it directly before paying for the doomed original call.
		// If it is rejected again, invalidate it and retry the original once.
		cachedRescue := false
		if promptMode != "custom" && rescueCacheKey != "" {
			if stage, ok := rescueCacheGet(rescueCacheKey); ok {
				cachedRescue = true
				if stream, err := p.sendChatWithAuthRetry(ctx, account, rescueApply(baseBody, stage),
					model, req, cfg, turnRequestID, vscodeConversationID, refreshed); err == nil {
					return finish(account, stream)
				} else if rescueableError(err) {
					rescueCacheDelete(rescueCacheKey)
				}
			}
		}

		stream, attemptErr := p.sendChatWithAuthRetry(
			ctx, account, baseBody, model, req, cfg, turnRequestID, vscodeConversationID, refreshed,
		)
		if attemptErr == nil {
			return finish(account, stream)
		}

		// 11-128 / unapproved-channel rescue: retry this same account with a
		// progressively rewritten body. It has its own stage budget and never
		// records an account error or consumes a failover attempt.
		if rescueableError(attemptErr) && promptMode != "custom" && !cachedRescue {
			if rescued, ok := p.tryRescue(ctx, account, baseBody, model, req, cfg,
				turnRequestID, vscodeConversationID, refreshed, promptMode); ok {
				return finish(account, rescued)
			}
		}

		pool.Release(account)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}

		currentUID := strings.TrimSpace(account.UID())
		if currentUID == "" {
			currentUID = uid
		}
		exclude[currentUID] = true

		var apiErr *APIError
		if errors.As(attemptErr, &apiErr) {
			if egressBackoff && (apiErr.Kind == KindNetwork || apiErr.Kind == KindTransport ||
				(apiErr.Kind == KindUpstream && (apiErr.Status == http.StatusBadGateway || apiErr.Status == http.StatusServiceUnavailable || apiErr.Status == http.StatusGatewayTimeout))) {
				transport.NoteEgressTransient(account.ProxyURL())
			}
			if apiErr.Kind == KindUpstream || apiErr.Kind == KindNetwork || apiErr.Kind == KindTransport {
				sawTransient = true
			}
			if apiErr.Kind == KindRateLimited {
				sawQuotaCap = sawQuotaCap || apiErr.QuotaCapped
				bestRate = shorterRateError(bestRate, apiErr)
			}
			if apiErr.Kind != KindInvalid && req.SessionKey != "" {
				pool.DemoteSession(req.SessionKey, currentUID)
			}
			switch apiErr.Kind {
			case KindInvalid, KindContentRejected:
				// The same request is invalid/rejected for every credential.
				return nil, apiErr
			case KindAuth:
				if apiErr.Terminal {
					_ = pool.NoteError(account, apiErr.SafeMessage(), false, true)
				} else {
					_ = pool.NoteError(account, apiErr.SafeMessage(), false, false)
				}
			case KindRateLimited:
				if apiErr.UpstreamCode == "14017" && p.realm == realmIntl && !trialAttempted[currentUID] {
					trialAttempted[currentUID] = true
					if result, trialErr := p.activateIntlTrial(ctx, account, false); trialErr == nil && result.Activated {
						if sameRateLimitError(bestRate, apiErr) {
							bestRate = nil
						}
						delete(exclude, currentUID)
						continue
					}
				}
				if apiErr.UpstreamCode == "14018" || apiErr.Status == http.StatusPaymentRequired {
					_ = pool.NoteBalanceExhausted(account, model, apiErr.SafeMessage())
					break
				}
				if freeModelCreditFallback && !account.IsPaidUser() && account.ModelIsFree(model) {
					preferPaid = true
				}
				if apiErr.ModelScoped {
					_ = pool.NoteModelError(account, model, apiErr.SafeMessage(), apiErr.RetryAfter)
				} else {
					wait := apiErr.RetryAfter
					if wait <= 0 {
						wait = accountRateCooldown
					}
					_ = pool.NoteCooldown(account, apiErr.SafeMessage(), wait)
				}
			case KindRestricted:
				_ = pool.NoteRestricted(account, apiErr.SafeMessage())
				if restrictedRotations >= cfg.Restricted403RotateMax {
					return nil, apiErr
				}
				restrictedRotations++
			case KindNetwork:
				// The machine has no DNS/route. Every credential would fail the
				// same way, so do not charge this account.
			default:
				if apiErr.Upstream500NoCode {
					// A bare upstream 500 is a transient server fault, not an
					// account failure: rotate without charging or cooling, and
					// schedule one delayed OAuth refresh for this account.
					p.schedule500TokenRefresh(account)
				} else {
					_ = pool.NoteError(account, apiErr.SafeMessage(), false, false)
				}
			}
		}
		lastErr = attemptErr
	}

	primaryErr := p.finalChatError(lastErr, bestRate, model, pool)
	// finalChatError may replace the 6004 error with the pool's admission
	// window, so remember the quota marker separately.
	if depth < maxModelFallbackHops && sawQuotaCap {
		fallback := p.modelFallbackConfig(settings)
		if fallback.Enabled {
			visited = cloneBoolMap(visited)
			if visited == nil {
				visited = make(map[string]bool)
			}
			visited[strings.ToLower(model)] = true
			for _, candidate := range p.fallbackCandidates(model, fallback, visited, req.AllowedModels) {
				next := req
				next.Model = candidate
				if stream, err := p.openChatDepth(ctx, next, cfg, false, depth+1, visited); err == nil {
					return stream, nil
				}
			}
		}
	}
	if allowFallback {
		targets := p.exitFallbackTargets(req, model, primaryErr, cfg)
		var fallbackErr error
		for _, target := range targets {
			next := providers.WithModel(originalRequest, target.model)
			var stream providers.ChatStream
			var err error
			if target.external != nil {
				stream, err = target.external.OpenChat(ctx, next)
			} else {
				stream, err = target.provider.openChat(ctx, next, target.config, false)
			}
			if err == nil {
				return stream, nil
			}
			fallbackErr = err
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
		}
		if fallbackErr != nil {
			return nil, fallbackErr
		}
	}
	return nil, primaryErr
}

func (p *Provider) finalChatError(lastErr error, bestRate *APIError, model string, pool *Pool) error {
	if pool != nil {
		if wait, reason, poolBusy := pool.AdmissionWait(model, nil); wait > 0 {
			var admission *APIError
			if poolBusy {
				admission = poolBusyError(reason)
			} else {
				admission = rateAdmissionError(reason, wait)
			}
			if bestRate == nil || admission.RetryAfter < bestRate.RetryAfter {
				return admission
			}
		}
	}
	if bestRate != nil {
		return bestRate
	}
	if lastErr != nil {
		var apiErr *APIError
		if errors.As(lastErr, &apiErr) {
			return apiErr
		}
		if errors.Is(lastErr, context.Canceled) || errors.Is(lastErr, context.DeadlineExceeded) {
			return lastErr
		}
		return newAPIError(KindAuth, http.StatusBadGateway,
			"WorkBuddy account credentials could not be prepared; sign in again")
	}
	message := "no usable WorkBuddy account is available"
	if strings.TrimSpace(p.realm) != "" {
		message = fmt.Sprintf("no usable WorkBuddy account is available for realm %q; add or enable one at the dashboard", p.realm)
	}
	return newAPIError(KindUnavailable, http.StatusServiceUnavailable, message)
}

func rateAdmissionError(reason string, wait time.Duration) *APIError {
	if wait <= 0 {
		wait = time.Second
	}
	if wait < time.Second {
		wait = time.Second
	}
	if strings.TrimSpace(reason) == "" {
		reason = "WorkBuddy admission is temporarily blocked; retry shortly"
	}
	return &APIError{
		Kind:       KindRateLimited,
		Status:     http.StatusTooManyRequests,
		Message:    reason,
		RetryAfter: wait,
		ResetAt:    time.Now().Add(wait),
	}
}

// poolBusyError is v1's full-pool concurrency answer: 429, string code
// pool_busy, and a fixed 5-second retry. It is not a 503 because waiting or
// retrying genuinely helps; the pool itself is healthy.
func poolBusyError(reason string) *APIError {
	if strings.TrimSpace(reason) == "" {
		reason = "every usable WorkBuddy account is already serving its concurrency cap"
	}
	wait := 5 * time.Second
	return &APIError{
		Kind:       KindRateLimited,
		Status:     http.StatusTooManyRequests,
		Message:    reason,
		Code:       "pool_busy",
		RetryAfter: wait,
		ResetAt:    time.Now().Add(wait),
	}
}

// shorterRateError keeps the shortest wait seen during one request. v1 reports
// the pool's earliest model/account window, not whichever account happened to
// fail last.
func shorterRateError(current, candidate *APIError) *APIError {
	if candidate == nil {
		return current
	}
	if current == nil || current.RetryAfter <= 0 ||
		(candidate.RetryAfter > 0 && candidate.RetryAfter < current.RetryAfter) {
		copied := *candidate
		return &copied
	}
	return current
}

// sameRateLimitError compares the rate-limit fields that shorterRateError
// copies, so callers can clear a stale bestRate without relying on pointer
// identity.
func sameRateLimitError(a, b *APIError) bool {
	if a == nil || b == nil {
		return false
	}
	return a.Kind == b.Kind &&
		a.Status == b.Status &&
		a.UpstreamCode == b.UpstreamCode &&
		a.Message == b.Message &&
		a.RetryAfter == b.RetryAfter &&
		a.ResetAt.Equal(b.ResetAt)
}

func isLocalNetworkError(err error) bool {
	if err == nil {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	text := strings.ToLower(err.Error())
	for _, marker := range []string{
		"gaierror", "getaddrinfo failed", "name or service not known",
		"nodename nor servname", "temporary failure in name resolution",
		"no such host", "server misbehaving", "network is unreachable",
		"network is down", "no route to host", "host is unreachable",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func (p *Provider) shouldRealmFallback(req providers.ChatRequest, model string, primaryErr error, cfg Config) bool {
	if p == nil || p.realm != realmIntl || !cfg.RealmFallbackEnabled {
		return false
	}
	if req.AllowRealmFallback != nil && !*req.AllowRealmFallback {
		return false
	}
	if req.Headers != nil && strings.TrimSpace(req.Headers.Get("X-Realm")) != "" {
		return false
	}
	peer := p.Peer()
	if peer == nil || peer.realm != realmCN {
		return false
	}
	var apiErr *APIError
	if !errors.As(primaryErr, &apiErr) {
		return false
	}
	if apiErr.Kind != KindRateLimited && apiErr.Kind != KindUnavailable {
		return false
	}
	if !p.offersModel(model) || !peer.offersModel(model) {
		return false
	}
	peerPool := peer.Pool()
	if peerPool == nil || peerPool.CountReady(model) == 0 {
		return false
	}
	return true
}

// offersModel performs a non-network catalogue check: the live/last-good
// snapshot first, then the bundled realm table. Fallback must not trigger a
// catalogue discovery round-trip from inside a failed chat request.
func (p *Provider) offersModel(model string) bool {
	model = strings.TrimSpace(model)
	if p == nil || model == "" {
		return false
	}
	if _, ok := staticMetaForRealm(p.realm, model); ok {
		return true
	}
	entries := p.snapshotCatalog().entries
	if len(entries) == 0 {
		entries = mergeCatalog(nil, p.realm, false, "bundled")
	}
	for _, entry := range entries {
		if strings.EqualFold(strings.TrimSpace(entry.ID), model) {
			return true
		}
	}
	return false
}

// tryRescue retries one account's 11-128 rejection through the rescue stages.
// It returns the successful stream; on failure the caller keeps the original
// error and releases the slot. The account is never charged for these
// attempts. A cached stage is tried first; if it is rejected again the cache
// entry is invalidated and the original body gets one more chance.
func (p *Provider) tryRescue(
	ctx context.Context,
	account *Account,
	baseBody map[string]any,
	model string,
	req providers.ChatRequest,
	cfg Config,
	turnRequestID, vscodeConversationID string,
	refreshed map[string]bool,
	promptMode string,
) (*chatStream, bool) {
	messages, _ := baseBody["messages"].([]any)
	key := rescueKey(p.realm, model, promptMode, messages, baseBody["tools"])

	for stage := rescueStageSplit; stage <= rescueStageNeutral; stage++ {
		stream, err := p.sendChatWithAuthRetry(ctx, account, rescueApply(baseBody, stage),
			model, req, cfg, turnRequestID, vscodeConversationID, refreshed)
		if err == nil {
			rescueCachePut(key, stage)
			return stream, true
		}
		if !rescueableError(err) {
			return nil, false
		}
	}
	return nil, false
}

func (p *Provider) sendChatWithAuthRetry(
	ctx context.Context,
	account *Account,
	baseBody map[string]any,
	model string,
	req providers.ChatRequest,
	cfg Config,
	turnRequestID, vscodeConversationID string,
	refreshed map[string]bool,
) (*chatStream, error) {
	attemptedRefresh := false
	for {
		requestSnapshot := tokenAccountSnapshotOf(account)
		stream, err := p.sendChatOnce(ctx, account, baseBody, model, req, cfg, turnRequestID, vscodeConversationID)
		if err == nil {
			return stream, nil
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Kind != KindAuth || apiErr.Status != http.StatusUnauthorized {
			return nil, err
		}

		uid := strings.TrimSpace(account.UID())
		if uid == "" {
			uid = account.UID()
		}
		if attemptedRefresh || refreshed[uid] {
			p.recordAccountAuthError(account, requestSnapshot, apiErr.SafeMessage())
			apiErr.Terminal = true
			return nil, apiErr
		}
		attemptedRefresh = true
		refreshed[uid] = true

		snapshot := requestSnapshot
		if tokenAuthIsAPIKey(snapshot.auth) || strings.TrimSpace(snapshot.auth.RefreshToken) == "" {
			p.recordAccountAuthError(account, snapshot, apiErr.SafeMessage())
			apiErr.Terminal = true
			return nil, apiErr
		}
		beforeToken := strings.TrimSpace(snapshot.auth.AccessToken)
		if refreshErr := p.ForceRefresh(ctx, account); refreshErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, newAPIError(KindAuth, http.StatusBadGateway,
				"WorkBuddy account credential refresh failed; sign in again")
		}
		afterToken := strings.TrimSpace(tokenAccountSnapshotOf(account).auth.AccessToken)
		if afterToken == beforeToken {
			// ForceRefresh can return nil for a transient refresh failure while
			// the old token is still locally valid. The upstream already
			// rejected that token, so retrying it would only produce a second
			// 401 for the same request.
			return nil, newAPIError(KindAuth, http.StatusBadGateway,
				"WorkBuddy account credential refresh did not rotate; sign in again")
		}
		// Retry the same account and the same acquired slot once.
	}
}

func (p *Provider) sendChatOnce(
	ctx context.Context,
	account *Account,
	baseBody map[string]any,
	model string,
	req providers.ChatRequest,
	cfg Config,
	turnRequestID, vscodeConversationID string,
) (*chatStream, error) {
	account.mu.RLock()
	auth := cloneAuth(account.Auth)
	proxyURL := strings.TrimSpace(account.Auth.ProxyURL)
	account.mu.RUnlock()

	product := normalizeProduct(auth.Product)
	upstreamModel := p.resolveIntlModelAlias(model)
	body := baseBody
	if upstreamModel != model {
		body = cloneMap(baseBody)
		body["model"] = upstreamModel
	}
	if promptCacheKeyEnabled() {
		body = injectChatPromptCacheKey(body, auth.UID, req.SessionKey)
	}
	conversationID := ""
	if product == productVSCode {
		conversationID = strings.TrimSpace(vscodeConversationID)
		if conversationID == "" {
			conversationID = newMessageID()
		}
	} else if strings.TrimSpace(req.SessionKey) != "" {
		conversationID = conversationIDFor(auth.UID, req.SessionKey)
	}
	if conversationID == "" {
		if product == productVSCode {
			conversationID = newMessageID()
		} else {
			conversationID = newConversationID()
		}
	}
	seed := conversationID
	if strings.TrimSpace(seed) == "" {
		seed = turnRequestID
	}
	body, err := chatBodyForProduct(body, product, cfg.Versions(), seed)
	if err != nil {
		return nil, err
	}
	deviceToken, deviceTokenError := p.chatDeviceToken(auth, product)
	headers := p.chatHeaders(auth, product, upstreamModel, conversationID, turnRequestID, deviceToken, deviceTokenError, cfg)
	desktopCompat := product == productDesktop && desktopChatCompatEffective(cfg.DesktopChatCompat)
	if desktopCompat {
		body = injectConversationFields(body, headers.Get("X-Conversation-Request-ID"))
	}
	data, err := marshalCompactJSON(body)
	if err != nil {
		return nil, newAPIError(KindInvalid, http.StatusBadRequest, "chat request could not be encoded")
	}
	compressed := product == productCLI || product == productVSCode || desktopCompat
	if compressed {
		data, err = gzipBody(data)
		if err != nil {
			return nil, newAPIError(KindInvalid, http.StatusBadRequest, "chat request could not be compressed")
		}
		headers.Set("Content-Encoding", "gzip")
	}

	doer := p.chatDoer
	if doer == nil {
		doer = p.transport
	}
	if doer == nil {
		return nil, newAPIError(KindUnavailable, http.StatusServiceUnavailable, "WorkBuddy chat transport is unavailable")
	}

	requestCtx, cancel := context.WithCancel(ctx)
	requestCtx = transport.WithAccountUID(requestCtx, auth.UID)
	var headerTimedOut atomic.Bool
	headerTimeout := chatHeaderTimeout(cfg)
	timer := time.AfterFunc(headerTimeout, func() {
		headerTimedOut.Store(true)
		cancel()
	})

	request, err := http.NewRequestWithContext(
		requestCtx,
		http.MethodPost,
		strings.TrimRight(p.chatURLFor(product), "/")+chatPath,
		bytes.NewReader(data),
	)
	if err != nil {
		timer.Stop()
		cancel()
		return nil, newAPIError(KindInvalid, http.StatusBadRequest, "chat request could not be created")
	}
	request.Header = headers

	requestStarted := time.Now()
	response, err := doer.Do(requestCtx, request, proxyURL)
	timer.Stop()
	if err != nil {
		cancel()
		if p.transport != nil {
			p.transport.DropAccountIdle(auth.UID)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if headerTimedOut.Load() {
			return nil, newAPIError(KindTransport, http.StatusBadGateway,
				"WorkBuddy upstream response header timeout")
		}
		if isLocalNetworkError(err) {
			return nil, newAPIError(KindNetwork, http.StatusServiceUnavailable,
				"local network unavailable; check DNS/routes/proxy and retry")
		}
		return nil, newAPIError(KindTransport, http.StatusBadGateway,
			"WorkBuddy upstream network request failed")
	}
	if response == nil {
		cancel()
		return nil, newAPIError(KindUpstream, http.StatusBadGateway, "WorkBuddy upstream returned no response")
	}

	if headerTimedOut.Load() {
		if response.Body != nil {
			_ = response.Body.Close()
		}
		cancel()
		return nil, newAPIError(KindTransport, http.StatusBadGateway,
			"WorkBuddy upstream response header timeout")
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if response.Body == nil {
			cancel()
			return nil, newAPIError(KindUpstream, http.StatusBadGateway, "upstream returned no response body")
		}
		timeouts := chatStreamTimeoutsFor(cfg, req, model, chatReasoningEffort(baseBody))
		stream, streamErr := newChatStream(
			requestCtx,
			cancel,
			response.Body,
			response.Header.Get("Content-Encoding"),
			p.Pool(),
			account,
			p.realm,
			upstreamModel,
			timeouts,
		)
		if streamErr != nil {
			cancel()
			return nil, streamErr
		}
		stream.retryBody = baseBody
		stream.usageMu.Lock()
		stream.usage.Free = p.IsFreeModel(upstreamModel)
		stream.usageMu.Unlock()
		return stream, nil
	}

	bodyText := ""
	if response.Body != nil {
		errorTimeout := chatIdleTimeout(cfg)
		if remaining := chatHeaderTimeout(cfg) - time.Since(requestStarted); remaining > 0 && remaining < errorTimeout {
			errorTimeout = remaining
		}
		bodyText = readChatErrorBody(response.Body, response.Header.Get("Content-Encoding"), requestCtx, errorTimeout)
		_ = response.Body.Close()
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		cancel()
		return nil, ctxErr
	}
	cancel()
	safeMessage := p.safeChatError(account, bodyText)
	status := response.StatusCode
	rescueable := chatBodyHasRescueMarker(bodyText)

	switch status {
	case http.StatusBadRequest:
		apiErr := newAPIError(KindInvalid, status, safeMessage)
		apiErr.Rescueable = rescueable
		return nil, apiErr
	case http.StatusUnauthorized:
		return nil, newAPIError(KindAuth, status, safeMessage)
	case http.StatusForbidden:
		if chatRestrictionIsAccountLevel(bodyText) {
			return nil, newAPIError(KindRestricted, status, safeMessage)
		}
		apiErr := newAPIError(KindContentRejected, status, safeMessage)
		apiErr.Rescueable = rescueable
		return nil, apiErr
	case http.StatusTooManyRequests:
		return nil, p.chatRateLimitError(bodyText, response.Header.Get("Retry-After"), safeMessage)
	case http.StatusPaymentRequired:
		apiErr := p.chatRateLimitError(bodyText, response.Header.Get("Retry-After"), safeMessage)
		if apiErr.UpstreamCode == "" {
			apiErr.UpstreamCode = "14018"
		}
		if apiErr.UpstreamCode == "14018" {
			now := p.chatNowTime()
			until := nextCSTReset(now)
			apiErr.ModelScoped = false
			apiErr.QuotaCapped = true
			apiErr.ResetAt = until
			apiErr.RetryAfter = until.Sub(now)
		}
		return nil, apiErr
	default:
		if status >= 500 {
			apiErr := newAPIError(KindUpstream, status, safeMessage)
			if status == http.StatusInternalServerError && !chatBodyHasBusinessCode(bodyText) {
				apiErr.Upstream500NoCode = true
			}
			return nil, apiErr
		}
		return nil, newAPIError(KindUpstream, http.StatusBadGateway, safeMessage)
	}
}

func (p *Provider) chatNowTime() time.Time {
	if p != nil && p.pool != nil {
		return p.pool.nowTime()
	}
	return time.Now()
}

func (p *Provider) chatRateLimitError(bodyText, retryAfterHeader, safeMessage string) *APIError {
	now := p.chatNowTime()
	code := chatBodyBusinessCode(bodyText)
	if code == "14018" {
		until := nextCSTReset(now)
		apiErr := newAPIError(KindRateLimited, http.StatusTooManyRequests, safeMessage)
		apiErr.ModelScoped = false
		apiErr.QuotaCapped = true
		apiErr.UpstreamCode = code
		apiErr.ResetAt = until
		apiErr.RetryAfter = until.Sub(now)
		return apiErr
	}
	resetAt := parseChatResetAt(bodyText, now)
	accountScoped := resetAt.IsZero() && chatAccountScopePhrase(bodyText) != ""
	wait := modelRateCooldown
	if !resetAt.IsZero() {
		wait = resetAt.Sub(now)
	} else if headerWait := parseChatRetryAfter(retryAfterHeader, now); headerWait > 0 {
		wait = headerWait
	} else if accountScoped {
		wait = accountRateCooldown
	}
	if wait < time.Second {
		wait = time.Second
	}
	apiErr := newAPIError(KindRateLimited, http.StatusTooManyRequests, safeMessage)
	apiErr.ModelScoped = !accountScoped
	apiErr.QuotaCapped = chatBodyHasQuotaCap(bodyText)
	apiErr.UpstreamCode = code
	apiErr.RetryAfter = wait
	apiErr.ResetAt = resetAt
	if apiErr.ResetAt.IsZero() {
		apiErr.ResetAt = now.Add(wait)
	}
	return apiErr
}

func (p *Provider) chatURLFor(product string) string {
	if p != nil && strings.TrimSpace(p.chatBaseURL) != "" {
		return strings.TrimSpace(p.chatBaseURL)
	}
	if p == nil {
		return ""
	}
	return p.EndpointFor(product)
}

func (p *Provider) chatHeaders(
	auth Auth,
	product, model, conversationID, turnRequestID, deviceToken, deviceTokenError string,
	cfg Config,
) http.Header {
	origin := oauthOriginForRealm(p.realm)
	language := "en-US"
	if p.realm == realmCN {
		language = "zh-CN"
	}

	headers := http.Header{}
	if product == productCLI || (product == productDesktop && desktopChatCompatEffective(cfg.DesktopChatCompat)) {
		headers.Set("Content-Type", "application/json")
		headers.Set("Accept", "application/json")
	} else {
		headers.Set("Content-Type", "application/json")
		headers.Set("Accept", "application/json, text/plain, */*")
		headers.Set("X-Requested-With", "XMLHttpRequest")
		headers.Set("Origin", origin)
		headers.Set("Referer", origin+"/")
		headers.Set("X-CodeBuddy-Request", "1")
		headers.Set("Accept-Language", language)
	}

	identity := buildIdentityHeaders(IdentityOptions{
		Realm:            p.realm,
		Product:          product,
		UID:              auth.UID,
		Token:            auth.AccessToken,
		Versions:         cfg.IdentityVersions,
		PrivateData:      cfg.PrivateData,
		ConversationID:   conversationID,
		SessionKey:       "",
		TurnRequestID:    turnRequestID,
		Model:            model,
		EnterpriseID:     auth.EnterpriseID,
		TenantID:         auth.EnterpriseID,
		DeviceToken:      deviceToken,
		DeviceTokenError: deviceTokenError,
		DesktopCompat:    cfg.DesktopChatCompat,
	})
	mergeHeaders(headers, identity)
	// v1's urllib sends identity; keep Go's transport from silently negotiating
	// gzip. Response decompression is still supported when an upstream ignores
	// this and returns Content-Encoding: gzip.
	headers.Set("Accept-Encoding", "identity")

	if auth.APIKey || IsAPIKeyToken(auth.AccessToken) {
		headers.Set("X-API-Key", auth.AccessToken)
	}
	return headers
}

func (p *Provider) chatDeviceToken(auth Auth, product string) (string, string) {
	token := ""
	if p != nil {
		token = ResolveDeviceTokenForAccount(p.accountsDir, p.realm, auth.UID, authDeviceToken(auth))
	}
	if product == productVSCode && strings.TrimSpace(auth.EnterpriseID) == "" &&
		strings.TrimSpace(token) == "" {
		return "", vscodeDeviceTokenError
	}
	return strings.TrimSpace(token), ""
}

func chatHeaderTimeout(cfg Config) time.Duration {
	seconds := cfg.TimeoutSeconds
	if seconds <= 0 {
		return chatDefaultHeaderTimeout
	}
	timeout := time.Duration(seconds * float64(time.Second))
	if timeout <= 0 {
		return chatDefaultHeaderTimeout
	}
	return timeout
}

func chatIdleTimeout(cfg Config) time.Duration {
	seconds := cfg.StreamTimeoutSeconds
	if seconds <= 0 {
		return chatDefaultIdleTimeout
	}
	timeout := time.Duration(seconds * float64(time.Second))
	if timeout <= 0 {
		return chatDefaultIdleTimeout
	}
	return timeout
}

func readChatErrorBody(body io.ReadCloser, contentEncoding string, ctx context.Context, timeout time.Duration) string {
	if body == nil {
		return ""
	}
	if timeout <= 0 {
		timeout = time.Second
	}
	if ctx == nil {
		ctx = context.Background()
	}
	type readResult struct {
		data []byte
		err  error
	}
	results := make(chan readResult, 1)
	go func() {
		raw, err := io.ReadAll(io.LimitReader(body, maxChatErrorBody))
		results <- readResult{data: raw, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var raw []byte
	select {
	case result := <-results:
		raw = result.data
		if result.err != nil && len(raw) == 0 {
			return ""
		}
	case <-ctx.Done():
		_ = body.Close()
		return ""
	case <-timer.C:
		_ = body.Close()
		return ""
	}
	if strings.Contains(strings.ToLower(strings.TrimSpace(contentEncoding)), "gzip") {
		if gzipReader, err := gzip.NewReader(bytes.NewReader(raw)); err == nil {
			decompressed, readErr := io.ReadAll(io.LimitReader(gzipReader, maxChatErrorBody))
			_ = gzipReader.Close()
			if readErr == nil {
				raw = decompressed
			}
		}
	}
	return string(raw)
}

func (p *Provider) safeChatError(account *Account, bodyText string) string {
	message := extractChatErrorMessage(bodyText)
	if message == "" {
		message = "upstream request failed"
	}
	if account != nil {
		account.mu.RLock()
		secretsToRedact := accountSecretValuesLocked(account)
		auth := account.Auth
		account.mu.RUnlock()
		if deviceToken := ResolveDeviceTokenForAccount(p.accountsDir, p.realm, auth.UID, authDeviceToken(auth)); deviceToken != "" {
			secretsToRedact = append(secretsToRedact, deviceToken)
		}
		message = redactAccountText(message, secretsToRedact)
	}
	message = strings.TrimSpace(message)
	if message == "" {
		message = "upstream request failed"
	}
	return truncateText(message, 300)
}

func extractChatErrorMessage(bodyText string) string {
	text := strings.TrimSpace(bodyText)
	if text == "" {
		return ""
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &root); err == nil && root != nil {
		if raw, ok := root["error"]; ok {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(raw, &nested); err == nil && nested != nil {
				if message := decodeChatString(nested["message"]); message != "" {
					return message
				}
			}
			if message := decodeChatString(raw); message != "" {
				return message
			}
		}
		for _, key := range []string{"msg", "message", "displayMsg", "detail"} {
			if message := decodeChatString(root[key]); message != "" {
				return message
			}
		}
		if nestedRaw, ok := root["data"]; ok {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(nestedRaw, &nested); err == nil && nested != nil {
				for _, key := range []string{"msg", "message", "displayMsg", "detail"} {
					if message := decodeChatString(nested[key]); message != "" {
						return message
					}
				}
			}
		}
	}
	if len([]rune(text)) <= 300 && !strings.HasPrefix(text, "<") {
		return text
	}
	return ""
}

// chatBodyHasBusinessCode mirrors v1's upstream_error_code presence check: a
// JSON body with a non-zero code (top-level, error, or data) names a business
// failure. A bare 500 with no such code is a transient upstream fault.
func chatBodyHasBusinessCode(bodyText string) bool {
	return chatBodyBusinessCode(bodyText) != ""
}

// chatBodyBusinessCode extracts the first non-zero upstream code from the
// top-level, error, or data envelopes.
func chatBodyBusinessCode(bodyText string) string {
	text := strings.TrimSpace(bodyText)
	if text == "" {
		return ""
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &root); err != nil || root == nil {
		return ""
	}
	envelopes := []map[string]json.RawMessage{root}
	for _, key := range []string{"error", "data"} {
		if raw, ok := root[key]; ok {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(raw, &nested); err == nil && nested != nil {
				envelopes = append(envelopes, nested)
			}
		}
	}
	for _, envelope := range envelopes {
		for _, key := range []string{"code", "errorCode", "error_code"} {
			raw, ok := envelope[key]
			if !ok {
				continue
			}
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				continue
			}
			if trimmed[0] == '"' {
				var code string
				if err := json.Unmarshal(trimmed, &code); err == nil {
					code = strings.TrimSpace(code)
					if code != "" && code != "0" {
						return code
					}
				}
				continue
			}
			var number json.Number
			if err := json.Unmarshal(trimmed, &number); err == nil {
				if value, err := number.Float64(); err == nil && value != 0 {
					return strings.TrimSpace(number.String())
				}
			}
		}
	}
	return ""
}

func decodeChatString(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}

func chatRestrictionIsAccountLevel(bodyText string) bool {
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(bodyText)), &root); err == nil && root != nil {
		candidates := []map[string]json.RawMessage{root}
		for _, key := range []string{"error", "data"} {
			if raw, ok := root[key]; ok {
				var nested map[string]json.RawMessage
				if err := json.Unmarshal(raw, &nested); err == nil && nested != nil {
					candidates = append(candidates, nested)
					if innerRaw, ok := nested["error"]; ok {
						var inner map[string]json.RawMessage
						if err := json.Unmarshal(innerRaw, &inner); err == nil && inner != nil {
							candidates = append(candidates, inner)
						}
					}
				}
			}
		}
		for _, candidate := range candidates {
			for _, key := range []string{"code", "errorCode"} {
				if raw, ok := candidate[key]; ok {
					var number json.Number
					if err := json.Unmarshal(raw, &number); err == nil {
						if parsed, err := number.Int64(); err == nil && parsed == 11140 {
							return true
						}
					}
					if text := decodeChatString(raw); text == "11140" {
						return true
					}
				}
			}
		}
	}
	lower := strings.ToLower(bodyText)
	for _, phrase := range restrictionPhrases {
		if phrase == "" {
			continue
		}
		if phrase[0] < 0x80 {
			if strings.Contains(lower, phrase) {
				return true
			}
		} else if strings.Contains(bodyText, phrase) {
			return true
		}
	}
	return false
}

func chatAccountScopePhrase(bodyText string) string {
	lower := strings.ToLower(bodyText)
	for _, phrase := range accountScopePhrases {
		if phrase == "" {
			continue
		}
		if phrase[0] < 0x80 {
			if chatContainsWord(lower, phrase) {
				return phrase
			}
		} else if strings.Contains(bodyText, phrase) {
			return phrase
		}
	}
	return ""
}

func chatContainsWord(haystack, needle string) bool {
	for offset := 0; offset+len(needle) <= len(haystack); {
		index := strings.Index(haystack[offset:], needle)
		if index < 0 {
			return false
		}
		start := offset + index
		end := start + len(needle)
		leftOK := start == 0 || !chatWordByte(haystack[start-1])
		rightOK := end == len(haystack) || !chatWordByte(haystack[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func chatWordByte(value byte) bool {
	return (value >= 'a' && value <= 'z') ||
		(value >= 'A' && value <= 'Z') ||
		(value >= '0' && value <= '9') || value == '_'
}

func unescapeChatUnicode(text string) string {
	if !strings.Contains(text, `\u`) {
		return text
	}
	return chatUnicodeEscapePattern.ReplaceAllStringFunc(text, func(match string) string {
		code, err := strconv.ParseUint(match[2:], 16, 16)
		if err != nil {
			return match
		}
		return string(rune(code))
	})
}

func parseChatRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseFloat(value, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		return time.Duration(seconds * float64(time.Second))
	}
	if when, err := http.ParseTime(value); err == nil {
		wait := when.Sub(now)
		if wait > 0 {
			return wait
		}
	}
	return 0
}

func parseChatResetAt(bodyText string, now time.Time) time.Time {
	text := unescapeChatUnicode(strings.TrimSpace(bodyText))
	if text == "" {
		return time.Time{}
	}
	if reset := chatResetAtFromJSON(text); !reset.IsZero() {
		return chatClampResetAt(reset, now)
	}
	match := chatResetAtPatternEnglish.FindStringSubmatch(text)
	if match == nil {
		match = chatResetAtPatternBare.FindStringSubmatch(text)
	}
	if match == nil {
		return time.Time{}
	}
	stamp := strings.ReplaceAll(match[1], "T", " ")
	base, err := time.Parse("2006-01-02 15:04:05", stamp)
	if err != nil {
		return time.Time{}
	}
	offsetSeconds := 0
	if tz := chatResetOffsetPattern.FindStringSubmatch(text); tz != nil {
		hours, _ := strconv.Atoi(tz[1])
		minutes := 0
		if tz[2] != "" {
			minutes, _ = strconv.Atoi(tz[2])
		}
		offsetSeconds = hours * 3600
		if hours >= 0 {
			offsetSeconds += minutes * 60
		} else {
			offsetSeconds -= minutes * 60
		}
	}
	return chatClampResetAt(base.Add(-time.Duration(offsetSeconds)*time.Second), now)
}

func chatResetAtFromJSON(text string) time.Time {
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &root); err != nil || root == nil {
		return time.Time{}
	}
	for _, key := range []string{"reset_at", "resetAt"} {
		raw, ok := root[key]
		if !ok {
			continue
		}
		var number json.Number
		if err := json.Unmarshal(raw, &number); err != nil {
			continue
		}
		seconds, err := number.Float64()
		if err != nil || seconds <= 0 {
			continue
		}
		if seconds > 1e11 {
			seconds /= 1000
		}
		return time.Unix(int64(seconds), 0)
	}
	return time.Time{}
}

func chatClampResetAt(value, now time.Time) time.Time {
	max := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	if value.Before(now) || value.After(max) {
		return time.Time{}
	}
	return value
}

// ---------------------------------------------------------------------------
// Request body: raw copy, normalization, product wire shape
// ---------------------------------------------------------------------------

func (p *Provider) buildChatBody(req providers.ChatRequest) (map[string]any, string, error) {
	body := decodeChatRawObject(req.Raw)
	if body == nil {
		body = map[string]any{}
	}
	// Compatibility-only request fields are accepted at the API edge but have
	// no WorkBuddy upstream meaning; do not forward them as unknown Chat fields.
	for _, key := range []string{"store", "prompt_cache_retention", "client_metadata"} {
		delete(body, key)
	}
	if _, exists := body["messages"]; !exists && len(req.Messages) > 0 {
		var messages []any
		for _, raw := range req.Messages {
			value, ok := decodeChatRawValue(raw)
			if ok {
				messages = append(messages, value)
			}
		}
		body["messages"] = messages
	}

	model := strings.TrimSpace(req.Model)
	if model == "" {
		if text, ok := body["model"].(string); ok {
			model = strings.TrimSpace(text)
		}
	}
	model = p.canonicalModelID(model)
	if model == "" {
		return nil, "", newAPIError(KindInvalid, http.StatusBadRequest, "model is required")
	}
	body["model"] = model
	applyChatReasoningRule(body, model, p.reasoningMetaForModel(model), reasoningrules.ParseSettings(p.settingsSnapshot()))

	messages, _ := body["messages"].([]any)
	messages = normalizeChatRoles(messages)
	messages = sanitizeChatMessages(messages)
	messages = fillEmptyChatTextParts(messages)
	messages = backfillChatReasoning(messages, model, chatThinkingEnabled(body, model))
	messages = mirrorUpstreamReasoning(messages, model)
	if len(messages) == 0 {
		messages = []any{map[string]any{"role": "system", "content": defaultChatSystemPrompt}}
	} else {
		first, _ := messages[0].(map[string]any)
		if first == nil || first["role"] != "system" {
			messages = append([]any{map[string]any{"role": "system", "content": defaultChatSystemPrompt}}, messages...)
		}
	}
	body["messages"] = messages

	if err := p.normalizeChatBody(body, model); err != nil {
		return nil, "", err
	}
	for key := range body {
		if strings.HasPrefix(key, "_") {
			delete(body, key)
		}
	}
	if tools, exists := body["tools"]; exists {
		body["tools"] = sanitizeTools(tools)
	}
	return body, model, nil
}

func decodeChatRawObject(raw map[string]json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(raw))
	for key, value := range raw {
		decoded, ok := decodeChatRawValue(value)
		if !ok {
			continue
		}
		out[key] = decoded
	}
	return out
}

func decodeChatRawValue(raw json.RawMessage) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	return value, true
}

func (p *Provider) canonicalModelID(model string) string {
	model = strings.TrimSpace(model)
	if p == nil || model == "" {
		return model
	}
	entries := p.snapshotCatalog().entries
	if len(entries) == 0 {
		entries = mergeCatalog(nil, p.realm, false, "bundled")
	}
	for _, entry := range entries {
		if entry.ID == model {
			return entry.ID
		}
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.ID, model) {
			return entry.ID
		}
	}
	return model
}

// fillEmptyChatTextParts replaces empty, null, or missing text parts with one
// space. Upstream validates every type:"text" part and answers 400 / 11151 for
// an empty text, retiring the conversation. It also handles the common
// tool-result shape where a string content starts with "[" and upstream sniffs
// it as a parts array. Unknown types, non-array content, and non-empty parts
// are preserved byte-for-byte.
func fillEmptyChatTextParts(messages []any) []any {
	out := make([]any, 0, len(messages))
	for _, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok {
			out = append(out, raw)
			continue
		}
		copied := cloneMap(message)
		switch content := message["content"].(type) {
		case []any:
			parts, changed := fillEmptyTextPartList(content)
			if changed {
				copied["content"] = parts
			}
		case string:
			if parts, ok := sniffedTextParts(content); ok {
				if filled, changed := fillEmptyTextPartList(parts); changed {
					if encoded, err := json.Marshal(filled); err == nil {
						copied["content"] = string(encoded)
					}
				}
			}
		}
		out = append(out, copied)
	}
	return out
}

func fillEmptyTextPartList(parts []any) ([]any, bool) {
	out := make([]any, len(parts))
	changed := false
	for index, part := range parts {
		item, ok := part.(map[string]any)
		if !ok || creditText(item["type"]) != "text" {
			out[index] = part
			continue
		}
		text, exists := item["text"]
		if exists && text != nil && creditText(text) != "" {
			out[index] = part
			continue
		}
		copied := cloneMap(item)
		copied["text"] = " "
		out[index] = copied
		changed = true
	}
	return out, changed
}

func sniffedTextParts(content string) ([]any, bool) {
	trimmed := strings.TrimSpace(content)
	if !strings.HasPrefix(trimmed, "[") {
		return nil, false
	}
	var parts []any
	if err := json.Unmarshal([]byte(trimmed), &parts); err != nil || len(parts) == 0 {
		return nil, false
	}
	for _, part := range parts {
		if _, ok := part.(map[string]any); !ok {
			return nil, false
		}
	}
	return parts, true
}

func normalizeChatRoles(messages []any) []any {
	out := make([]any, 0, len(messages))
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			out = append(out, item)
			continue
		}
		if role, _ := message["role"].(string); role == "developer" {
			copied := cloneMap(message)
			copied["role"] = "system"
			out = append(out, copied)
			continue
		}
		out = append(out, message)
	}
	return out
}

func chatThinkingEnabled(body map[string]any, model string) bool {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "deepseek") {
		return false
	}
	if thinking, ok := body["thinking"].(map[string]any); ok {
		if strings.EqualFold(strings.TrimSpace(fmt.Sprint(thinking["type"])), "disabled") {
			return false
		}
	}
	effort := chatReasoningEffort(body)
	return !chatIsThinkingOff(effort)
}

func chatReasoningEffort(body map[string]any) string {
	for _, key := range []string{"reasoning_effort", "reasoningEffort"} {
		if value, ok := body[key].(string); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func backfillChatReasoning(messages []any, model string, thinkingEnabled bool) []any {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "deepseek") {
		return messages
	}
	hasTrace := false
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if text, ok := message["reasoning"].(string); ok && text != "" {
			hasTrace = true
			break
		}
		if _, ok := message["reasoning_content"]; ok {
			hasTrace = true
			break
		}
	}
	if !thinkingEnabled && !hasTrace {
		return messages
	}

	out := make([]any, 0, len(messages))
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok || message["role"] != "assistant" {
			out = append(out, item)
			continue
		}
		copied := cloneMap(message)
		reasoning, ok := copied["reasoning_content"].(string)
		if !ok {
			legacy, _ := copied["reasoning"].(string)
			reasoning = legacy
			copied["reasoning_content"] = reasoning
		}
		existing, _ := copied["reasoning"].(string)
		if existing == "" {
			if reasoning != "" {
				copied["reasoning"] = reasoning
			} else {
				copied["reasoning"] = " "
			}
		}
		out = append(out, copied)
	}
	return out
}

// mirrorUpstreamReasoning copies a non-empty reasoning_content into the
// `reasoning` field for models whose upstream reads that legacy field. It does
// not overwrite an existing non-empty reasoning value and never adds a blank
// placeholder.
func mirrorUpstreamReasoning(messages []any, model string) []any {
	prefixes := []string{"kimi", "glm", "minimax", "mimo", "step", "space-bunny"}
	name := strings.ToLower(strings.TrimSpace(model))
	matched := false
	for _, prefix := range prefixes {
		if name == prefix || strings.HasPrefix(name, prefix+"-") {
			matched = true
			break
		}
	}
	if !matched {
		return messages
	}
	out := make([]any, 0, len(messages))
	for _, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok || message["role"] != "assistant" {
			out = append(out, raw)
			continue
		}
		copied := cloneMap(message)
		reasoningContent, _ := copied["reasoning_content"].(string)
		reasoning, _ := copied["reasoning"].(string)
		if strings.TrimSpace(reasoningContent) != "" && strings.TrimSpace(reasoning) == "" {
			copied["reasoning"] = reasoningContent
		}
		out = append(out, copied)
	}
	return out
}

func (p *Provider) normalizeChatBody(body map[string]any, model string) error {
	if body == nil {
		return newAPIError(KindInvalid, http.StatusBadRequest, "invalid chat body")
	}
	settings := p.settingsSnapshot()
	if settingflags.DefaultFalse(settings, "history_repetition_scrub_enabled") {
		if messages, ok := body["messages"].([]any); ok {
			if scrubbed, changed := scrubRepeatedHistory(messages); changed {
				body["messages"] = scrubbed
			}
		}
	}
	reasoning := p.reasoningMetaForModel(model)
	if settingflags.DefaultTrue(settings, "reasoning_effort_map") {
		if settingflags.DefaultFalse(settings, "effort_aliases_enabled") {
			mapChatEffortAliases(body, reasoning)
		}
		mapChatReasoningEffort(body, reasoning)
	}
	translateChatMaxTokens(body)
	clampGPTMaxTokens(body, model)
	normalizeChatToolChoice(body)
	normalizeChatTools(body)
	inlineKimiToolSchemas(body, model)
	normalizeChatStop(body)
	if _, exists := body["max_tokens"]; !exists {
		if limit := p.defaultMaxOutputTokens(model); limit > 0 {
			body["max_tokens"] = limit
		}
	}
	applyDeepSeekThinking(body, model, reasoning)
	ensureExplicitChatEffort(body, model, reasoning)

	body["stream"] = true
	if options, ok := body["stream_options"].(map[string]any); ok && options != nil {
		options["include_usage"] = true
		body["stream_options"] = options
	} else {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	return nil
}

func promptCacheKeyEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WB_PROMPT_CACHE_KEY"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// injectChatPromptCacheKey mirrors v1's opt-in prompt_cache_key. The key is
// account-scoped: a shared key could let one account read another's cached
// prefix. An explicit client key is never overwritten.
func injectChatPromptCacheKey(base map[string]any, uid, sessionKey string) map[string]any {
	if base == nil {
		return base
	}
	if existing, ok := base["prompt_cache_key"].(string); ok && strings.TrimSpace(existing) != "" {
		return base
	}
	conversation := strings.TrimSpace(sessionKey)
	for _, field := range []string{"conversation_id", "conversationId"} {
		if value, ok := base[field].(string); ok && strings.TrimSpace(value) != "" {
			conversation = strings.TrimSpace(value)
			break
		}
	}
	uid = strings.TrimSpace(uid)
	uid8 := uid
	if len(uid8) > 8 {
		uid8 = uid8[:8]
	}
	if uid8 == "" {
		uid8 = "-"
	}
	digest := sha256.Sum256([]byte(uid + "|" + conversation))
	out := make(map[string]any, len(base)+1)
	for key, value := range base {
		out[key] = value
	}
	out["prompt_cache_key"] = "wb2a-" + uid8 + "-" + hex.EncodeToString(digest[:16])
	return out
}

func chatBodyForProduct(base map[string]any, product string, versions Versions, seeds ...string) (map[string]any, error) {
	if base == nil {
		return nil, newAPIError(KindInvalid, http.StatusBadRequest, "invalid chat body")
	}
	body := make(map[string]any, len(base))
	for key, value := range base {
		body[key] = value
	}
	effective := versions.withDefaults()
	seed := ""
	if len(seeds) > 0 {
		seed = seeds[0]
	}
	switch normalizeProduct(product) {
	case productCLI:
		for _, key := range cliBodyDropFields {
			delete(body, key)
		}
		body["cache_retention"] = cliCacheRetention
		injectClientExtras(body, effective.CLI, seed)
	case productDesktop:
		injectClientExtras(body, effective.DesktopCLI, seed)
	}
	return body, nil
}

// injectClientExtras aligns outbound desktop/CLI chat bodies with 5.13.x
// captures. It fills only absent fields and never mutates caller values.
func injectClientExtras(body map[string]any, cliVersion, seed string) {
	if body == nil {
		return
	}
	if _, exists := body["cache_retention"]; !exists {
		body["cache_retention"] = cliCacheRetention
	}
	if _, exists := body["reasoning_summary"]; !exists && reasoningRequested(body) {
		body["reasoning_summary"] = "auto"
	}
	if _, exists := body["extra_vars"]; exists {
		return
	}
	if strings.TrimSpace(cliVersion) == "" {
		cliVersion = defaultDesktopCLI
	}
	harness, err := json.Marshal(map[string]any{
		"schemaVersion":   1,
		"harnessVersion":  cliVersion,
		"stepIndex":       0,
		"contextWindowId": contextWindowIDForSeed(seed),
		"agent":           map[string]any{"depth": 0},
	})
	if err != nil {
		return
	}
	body["extra_vars"] = map[string]any{
		"initiator":       messageInitiator(body),
		"interactionType": "chat",
		"harnessMetadata": string(harness),
	}
}

func reasoningRequested(body map[string]any) bool {
	if thinking, ok := body["thinking"].(map[string]any); ok {
		switch strings.ToLower(strings.TrimSpace(chatText(thinking["type"]))) {
		case "disabled":
			return false
		case "enabled":
			return true
		}
	}
	isActive := func(value any) bool {
		text, ok := value.(string)
		if !ok {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "", "none", "off", "disabled", "disable":
			return false
		default:
			return true
		}
	}
	for _, key := range []string{"reasoning_effort", "reasoningEffort"} {
		if isActive(body[key]) {
			return true
		}
	}
	if reasoning, ok := body["reasoning"].(map[string]any); ok && isActive(reasoning["effort"]) {
		return true
	}
	return false
}

func messageInitiator(body map[string]any) string {
	messages, _ := body["messages"].([]any)
	for index := len(messages) - 1; index >= 0; index-- {
		message, _ := messages[index].(map[string]any)
		if message == nil {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(chatText(message["role"])))
		if role == "system" {
			continue
		}
		if role == "tool" || role == "assistant" {
			return "agent"
		}
		if content, ok := message["content"].([]any); ok {
			for _, part := range content {
				if object, ok := part.(map[string]any); ok &&
					strings.EqualFold(strings.TrimSpace(chatText(object["type"])), "tool_result") {
					return "agent"
				}
			}
		}
		return "user"
	}
	return "user"
}

// injectConversationFields attaches this turn's request id to the last user
// message for the desktop compat profile, without mutating caller values.
func injectConversationFields(base map[string]any, requestID string) map[string]any {
	requestID = strings.TrimSpace(requestID)
	if base == nil || requestID == "" {
		return base
	}
	messages, ok := base["messages"].([]any)
	if !ok || len(messages) == 0 {
		return base
	}
	index := -1
	for i := len(messages) - 1; i >= 0; i-- {
		message, _ := messages[i].(map[string]any)
		if message == nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(chatText(message["role"])), "user") {
			index = i
			break
		}
	}
	if index < 0 {
		return base
	}
	current, _ := messages[index].(map[string]any)
	if current == nil {
		return base
	}
	if existing, _ := current["conversationRequestId"].(string); strings.TrimSpace(existing) != "" {
		return base
	}
	updated := make(map[string]any, len(current)+3)
	for key, value := range current {
		updated[key] = value
	}
	updated["conversationRequestId"] = requestID
	updated["startsNewUserRequest"] = true
	if strings.TrimSpace(chatText(updated["agent"])) == "" {
		updated["agent"] = "cli"
	}
	newMessages := append([]any(nil), messages...)
	newMessages[index] = updated
	out := make(map[string]any, len(base))
	for key, value := range base {
		out[key] = value
	}
	out["messages"] = newMessages
	return out
}

func chatText(value any) string {
	text, _ := value.(string)
	return text
}

// cliTrailingInteraction follows the CLI's initiator/interaction classifier for
// the trailing user message. A normal prompt is user/prompt; scheduled and
// teammate messages are agent-originated.
func cliTrailingInteraction(body map[string]any) (string, string) {
	messages, _ := body["messages"].([]any)
	for index := len(messages) - 1; index >= 0; index-- {
		message, _ := messages[index].(map[string]any)
		if message == nil {
			continue
		}
		if role, _ := message["role"].(string); role != "user" {
			break
		}
		if attached, _ := message["attachedContext"].(bool); attached {
			continue
		}
		if skip, _ := message["skipRun"].(bool); skip {
			continue
		}
		if _, exists := message["scheduledTaskTrigger"]; exists {
			return "agent", "schedule"
		}
		if teammate, exists := message["teammateMessage"]; exists {
			from := ""
			if object, ok := teammate.(map[string]any); ok {
				from, _ = object["from"].(string)
			}
			if from == "system" {
				return "agent", "notification"
			}
			return "agent", "teammate"
		}
		if compact, _ := message["isCompactInternal"].(bool); compact {
			return "agent", "prompt"
		}
		if meta, _ := message["isMeta"].(bool); meta {
			return "agent", "prompt"
		}
		return "user", "prompt"
	}
	return "agent", "prompt"
}

func marshalCompactJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

func translateChatMaxTokens(body map[string]any) {
	alias, exists := body["max_completion_tokens"]
	delete(body, "max_completion_tokens")
	if !exists {
		return
	}
	if _, exists := body["max_tokens"]; exists {
		return
	}
	number, ok := chatPositiveInt(alias)
	if ok {
		body["max_tokens"] = number
	}
}

func clampGPTMaxTokens(body map[string]any, model string) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "gpt-") {
		return
	}
	value, exists := body["max_tokens"]
	if !exists {
		return
	}
	number, ok := chatInteger(value)
	if ok && number < 16 {
		body["max_tokens"] = int64(16)
	}
}

func chatInteger(value any) (int64, bool) {
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Int64()
		if err != nil {
			floatValue, floatErr := typed.Float64()
			if floatErr != nil {
				return 0, false
			}
			number = int64(floatValue)
		}
		return number, true
	case float64:
		return int64(typed), true
	case float32:
		return int64(typed), true
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case int32:
		return int64(typed), true
	case string:
		number, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return number, err == nil
	default:
		return 0, false
	}
}

func chatPositiveInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Int64()
		if err != nil {
			floatValue, floatErr := typed.Float64()
			if floatErr != nil {
				return 0, false
			}
			number = int64(floatValue)
		}
		return number, number > 0
	case float64:
		return int64(typed), typed > 0
	case float32:
		return int64(typed), typed > 0
	case int:
		return int64(typed), typed > 0
	case int64:
		return typed, typed > 0
	case int32:
		return int64(typed), typed > 0
	case string:
		number, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return number, err == nil && number > 0
	default:
		return 0, false
	}
}

func normalizeChatStop(body map[string]any) {
	value, exists := body["stop"]
	if !exists {
		return
	}
	var stops []string
	switch typed := value.(type) {
	case string:
		if typed != "" {
			stops = []string{typed}
		}
	case []any:
		for _, item := range typed {
			if text, ok := item.(string); ok && text != "" {
				stops = append(stops, text)
			}
		}
	case []string:
		for _, text := range typed {
			if text != "" {
				stops = append(stops, text)
			}
		}
	}
	if len(stops) == 0 {
		delete(body, "stop")
		return
	}
	body["stop"] = stops
}

func normalizeChatToolChoice(body map[string]any) {
	value, exists := body["tool_choice"]
	if !exists {
		return
	}
	switch typed := value.(type) {
	case string:
		choice := strings.TrimSpace(typed)
		if choice == "" {
			delete(body, "tool_choice")
			break
		}
		if strings.EqualFold(choice, "none") {
			body["tool_choice"] = "none"
		} else {
			// v1 passes every non-empty string through, including future or
			// provider-specific values it does not know.
			body["tool_choice"] = choice
		}
	case map[string]any:
		kind := strings.ToLower(strings.TrimSpace(fmt.Sprint(typed["type"])))
		switch kind {
		case "none", "auto", "required":
			body["tool_choice"] = kind
		case "function":
			name := ""
			if function, ok := typed["function"].(map[string]any); ok {
				name, _ = function["name"].(string)
			}
			if strings.TrimSpace(name) == "" {
				name, _ = typed["name"].(string)
			}
			if strings.TrimSpace(name) == "" {
				body["tool_choice"] = "auto"
			} else {
				body["tool_choice"] = strings.TrimSpace(name)
			}
		default:
			delete(body, "tool_choice")
		}
	default:
		delete(body, "tool_choice")
	}
}

func normalizeChatTools(body map[string]any) {
	if functions, ok := body["functions"]; ok {
		if _, hasTools := body["tools"]; !hasTools {
			if list, ok := functions.([]any); ok {
				tools := make([]any, 0, len(list))
				for _, item := range list {
					function, ok := item.(map[string]any)
					if !ok {
						continue
					}
					tools = append(tools, map[string]any{
						"type":     "function",
						"function": cloneMap(function),
					})
				}
				body["tools"] = tools
			}
		}
		delete(body, "functions")
	}

	value, exists := body["tools"]
	if !exists {
		return
	}
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		delete(body, "tools")
		return
	}

	normalized := make([]any, 0, len(list))
	seen := make(map[string]bool)
	for _, item := range list {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var function map[string]any
		if existing, ok := tool["function"].(map[string]any); ok {
			function = cloneMap(existing)
		} else if _, hasName := tool["name"]; hasName {
			description, _ := tool["description"].(string)
			function = map[string]any{
				"name":        tool["name"],
				"description": description,
				"parameters":  tool["parameters"],
			}
			if strict, ok := tool["strict"]; ok {
				function["strict"] = strict
			}
		}
		if function == nil {
			continue
		}
		name, _ := function["name"].(string)
		name = strings.TrimSpace(name)
		if !chatToolNamePattern.MatchString(name) || seen[name] {
			continue
		}
		seen[name] = true
		normalizeChatToolParameters(function)
		normalized = append(normalized, map[string]any{
			"type":     "function",
			"function": function,
		})
	}
	if len(normalized) == 0 {
		delete(body, "tools")
		return
	}
	body["tools"] = normalized
}

func normalizeChatToolParameters(function map[string]any) {
	if value, ok := function["description"]; ok && value != nil {
		if _, ok := value.(string); !ok {
			function["description"] = fmt.Sprint(value)
		}
	}
	parameters, ok := function["parameters"].(map[string]any)
	if !ok || parameters == nil {
		function["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
		return
	}
	copied := cloneMap(parameters)
	if kind, _ := copied["type"].(string); kind != "object" {
		copied["type"] = "object"
	}
	if properties, ok := copied["properties"].(map[string]any); !ok || properties == nil {
		copied["properties"] = map[string]any{}
	}
	normalizeChatSchema(copied)
	function["parameters"] = copied
}

var chatSchemaTypeAliases = map[string]string{
	"str": "string", "text": "string", "int": "integer", "bool": "boolean",
	"dict": "object", "list": "array", "float": "number",
}

var chatSchemaValidTypes = map[string]bool{
	"string": true, "number": true, "integer": true, "boolean": true,
	"array": true, "object": true, "null": true,
}

func normalizeChatSchema(schema map[string]any) {
	if schema == nil {
		return
	}
	for _, key := range []string{"description", "title", "format", "pattern", "items", "default"} {
		if value, exists := schema[key]; exists && value == nil {
			delete(schema, key)
		}
	}
	if value, exists := schema["type"]; exists {
		switch typed := value.(type) {
		case string:
			lower := strings.ToLower(strings.TrimSpace(typed))
			if mapped, ok := chatSchemaTypeAliases[lower]; ok {
				schema["type"] = mapped
			} else if chatSchemaValidTypes[lower] {
				schema["type"] = lower
			} else if _, hasProperties := schema["properties"]; hasProperties {
				schema["type"] = "object"
			} else if _, hasItems := schema["items"]; hasItems {
				schema["type"] = "array"
			} else {
				delete(schema, "type")
			}
		case []any:
			types := make([]any, 0, len(typed))
			for _, item := range typed {
				text := strings.ToLower(strings.TrimSpace(fmt.Sprint(item)))
				if mapped, ok := chatSchemaTypeAliases[text]; ok {
					text = mapped
				}
				if text != "" {
					types = append(types, text)
				}
			}
			if len(types) > 0 {
				schema["type"] = types
			} else {
				delete(schema, "type")
			}
		}
	}
	if schema["type"] == "object" || schema["properties"] != nil {
		if schema["type"] == nil {
			schema["type"] = "object"
		}
		if properties, ok := schema["properties"].(map[string]any); !ok || properties == nil {
			schema["properties"] = map[string]any{}
		}
	}
	if required, exists := schema["required"]; exists {
		switch typed := required.(type) {
		case []any:
			cleaned := make([]any, 0, len(typed))
			for _, item := range typed {
				if item == nil {
					continue
				}
				text := strings.TrimSpace(fmt.Sprint(item))
				if text != "" {
					cleaned = append(cleaned, text)
				}
			}
			if len(cleaned) > 0 {
				schema["required"] = cleaned
			} else {
				delete(schema, "required")
			}
		case string:
			if strings.TrimSpace(typed) != "" {
				schema["required"] = []any{strings.TrimSpace(typed)}
			} else {
				delete(schema, "required")
			}
		default:
			delete(schema, "required")
		}
	}
	if items, exists := schema["items"]; exists {
		switch typed := items.(type) {
		case []any:
			var first map[string]any
			for _, item := range typed {
				if nested, ok := item.(map[string]any); ok {
					first = cloneMap(nested)
					break
				}
			}
			if first == nil {
				first = map[string]any{"type": "string"}
			}
			normalizeChatSchema(first)
			schema["items"] = first
		case map[string]any:
			normalizeChatSchema(typed)
		case nil:
			delete(schema, "items")
		}
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		for _, value := range properties {
			if nested, ok := value.(map[string]any); ok {
				normalizeChatSchema(nested)
			}
		}
	}
	for _, key := range []string{"$defs", "definitions"} {
		if definitions, ok := schema[key].(map[string]any); ok {
			for _, value := range definitions {
				if nested, ok := value.(map[string]any); ok {
					normalizeChatSchema(nested)
				}
			}
		}
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		if list, ok := schema[key].([]any); ok {
			for _, value := range list {
				if nested, ok := value.(map[string]any); ok {
					normalizeChatSchema(nested)
				}
			}
		}
	}
	providers.HardenSchemaKeywords(schema)
}

func chatIsThinkingOff(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "off", "none", "disabled", "disable":
		return true
	default:
		return false
	}
}

func (p *Provider) modelMetaFor(model string) map[string]any {
	if p == nil || strings.TrimSpace(model) == "" {
		return nil
	}
	entries := p.snapshotCatalog().entries
	if len(entries) == 0 {
		entries = mergeCatalog(nil, p.realm, false, "bundled")
	}
	for _, entry := range entries {
		if strings.EqualFold(strings.TrimSpace(entry.ID), strings.TrimSpace(model)) {
			return entry.Meta
		}
	}
	if meta, ok := staticMetaForRealm(p.realm, model); ok {
		return meta
	}
	return nil
}

func (p *Provider) defaultMaxOutputTokens(model string) int64 {
	meta := p.modelMetaFor(model)
	if meta == nil {
		return 0
	}
	number, ok := chatPositiveInt(meta["maxOutputTokens"])
	if !ok {
		return 0
	}
	return number
}

func (p *Provider) reasoningMetaForModel(model string) map[string]any {
	if p == nil || strings.TrimSpace(model) == "" {
		return nil
	}
	entries := p.snapshotCatalog().entries
	if len(entries) == 0 {
		entries = mergeCatalog(nil, p.realm, false, "bundled")
	}
	for _, entry := range entries {
		if strings.EqualFold(strings.TrimSpace(entry.ID), strings.TrimSpace(model)) {
			return normalizeReasoningMeta(entry.Meta)
		}
	}
	if meta, ok := staticMetaForRealm(p.realm, model); ok {
		return normalizeReasoningMeta(meta)
	}
	return nil
}

// normalizeReasoningMeta copies the model metadata's reasoning block and folds
// in the top-level fields that affect disableability (onlyReasoning and a
// top-level canDisableThinking). The returned map is safe to inspect without
// mutating the shared catalog metadata.
func normalizeReasoningMeta(meta map[string]any) map[string]any {
	reasoning, ok := meta["reasoning"].(map[string]any)
	if !ok {
		return nil
	}
	out := cloneMap(reasoning)
	if _, exists := out["canDisableThinking"]; !exists {
		if canDisable, ok := meta["canDisableThinking"].(bool); ok {
			out["canDisableThinking"] = canDisable
		}
	}
	if onlyReasoning, ok := meta["onlyReasoning"].(bool); ok {
		if _, exists := out["onlyReasoning"]; !exists {
			out["onlyReasoning"] = onlyReasoning
		}
	}
	return out
}

// chatReasoningCanDisable reports whether a model may disable thinking. An
// explicit canDisableThinking flag wins; otherwise fixed-effort and
// onlyReasoning models are treated as non-disableable.
func chatReasoningCanDisable(reasoning map[string]any) bool {
	if reasoning == nil {
		return true
	}
	if canDisable, ok := reasoning["canDisableThinking"].(bool); ok {
		return canDisable
	}
	if onlyReasoning, ok := reasoning["onlyReasoning"].(bool); ok && onlyReasoning {
		return false
	}
	if chatFixedEffort(reasoning) != "" {
		return false
	}
	return true
}

// applyChatReasoningRule applies model_reasoning_efforts to a WorkBuddy chat
// body. Always-thinking models cannot honour effort=none, so the applied none
// falls back to the first supported effort and the disabled thinking marker is
// removed.
func applyChatReasoningRule(body map[string]any, model string, reasoning map[string]any, rules reasoningrules.Rules) {
	effort, applied := reasoningrules.ApplyAny(body, rules, model)
	if !applied || effort != "none" || reasoning == nil {
		return
	}
	if chatReasoningCanDisable(reasoning) {
		return
	}
	fallback := chatFirstAllowedEffort(reasoning)
	if fallback == "" || strings.EqualFold(fallback, "none") {
		return
	}
	body["reasoning_effort"] = fallback
	delete(body, "thinking")
}

func chatFirstAllowedEffort(reasoning map[string]any) string {
	if efforts := chatStringList(reasoning["supportedEfforts"]); len(efforts) > 0 {
		return efforts[0]
	}
	if value, ok := reasoning["effort"].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

func mapChatReasoningEffort(body map[string]any, reasoning map[string]any) {
	key := ""
	for _, candidate := range []string{"reasoning_effort", "reasoningEffort"} {
		if _, exists := body[candidate]; exists {
			key = candidate
			break
		}
	}
	if key == "" {
		return
	}
	value, ok := body[key].(string)
	if !ok {
		return
	}
	requested := strings.TrimSpace(value)
	if requested == "" {
		return
	}
	if reasoning == nil {
		return
	}
	efforts := chatStringList(reasoning["supportedEfforts"])
	fixed, _ := reasoning["effort"].(string)
	fixed = strings.TrimSpace(fixed)
	replacement := ""
	if chatIsThinkingOff(requested) {
		if chatReasoningCanDisable(reasoning) {
			return
		}
		replacement = chatFallbackEffort(reasoning)
	} else if len(efforts) > 0 {
		for _, effort := range efforts {
			if strings.EqualFold(effort, requested) {
				return
			}
		}
		replacement = chatFallbackEffort(reasoning)
	} else if fixed != "" {
		if strings.EqualFold(fixed, requested) {
			return
		}
		replacement = chatFallbackEffort(reasoning)
	} else {
		return
	}
	if replacement == "" || strings.EqualFold(replacement, requested) {
		return
	}
	body[key] = replacement
}

// mapChatEffortAliases accepts Claude Desktop's xhigh/ultra vocabulary without
// overriding a model that explicitly declares those levels. Mapping happens
// before mapChatReasoningEffort so the normal unsupported-effort path is not
// triggered first.
func mapChatEffortAliases(body map[string]any, reasoning map[string]any) {
	if body == nil || reasoning == nil {
		return
	}
	key := ""
	for _, candidate := range []string{"reasoning_effort", "reasoningEffort"} {
		if _, exists := body[candidate]; exists {
			key = candidate
			break
		}
	}
	if key == "" {
		return
	}
	requested, ok := body[key].(string)
	if !ok {
		return
	}
	requested = strings.ToLower(strings.TrimSpace(requested))
	if requested != "xhigh" && requested != "ultra" {
		return
	}
	efforts := chatStringList(reasoning["supportedEfforts"])
	if len(efforts) == 0 {
		return
	}
	hasMax := false
	for _, effort := range efforts {
		if strings.EqualFold(effort, requested) {
			return
		}
		if strings.EqualFold(effort, "max") {
			hasMax = true
		}
	}
	if !hasMax {
		return
	}
	body[key] = "max"
}

func chatFallbackEffort(reasoning map[string]any) string {
	if value, ok := reasoning["defaultEffort"].(string); ok && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	efforts := chatStringList(reasoning["supportedEfforts"])
	if len(efforts) > 0 {
		return efforts[0]
	}
	if value, ok := reasoning["effort"].(string); ok && strings.TrimSpace(value) != "" {
		return strings.TrimSpace(value)
	}
	return ""
}

func chatStringList(value any) []string {
	switch typed := value.(type) {
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := strings.TrimSpace(fmt.Sprint(item)); text != "" {
				out = append(out, text)
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := strings.TrimSpace(item); text != "" {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

func applyDeepSeekThinking(body map[string]any, model string, reasoning map[string]any) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "deepseek") {
		return
	}
	thinking, _ := body["thinking"].(map[string]any)
	optedOut := false
	if thinking != nil {
		optedOut = strings.EqualFold(strings.TrimSpace(fmt.Sprint(thinking["type"])), "disabled")
	}
	effort := chatReasoningEffort(body)
	if chatIsThinkingOff(effort) {
		optedOut = true
	}
	if optedOut {
		return
	}
	if _, exists := body["thinking"]; !exists {
		body["thinking"] = map[string]any{"type": "enabled"}
	}
	if effort == "" {
		mode := chatDefaultReasoningEffortMode()
		if mode == "off" {
			return
		}
		chosen := chatDefaultEffort(reasoning)
		if chosen == "" && mode == "high" {
			chosen = "high"
		}
		if chosen != "" {
			body["reasoning_effort"] = chosen
		}
	}
}

func chatDefaultReasoningEffortMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WB_DEFAULT_REASONING_EFFORT"))) {
	case "off", "none", "0", "false", "no":
		return "off"
	case "catalog", "model", "default":
		return "catalog"
	default:
		return "high"
	}
}

func chatDefaultEffort(reasoning map[string]any) string {
	if reasoning == nil {
		return ""
	}
	value, _ := reasoning["defaultEffort"].(string)
	return strings.TrimSpace(value)
}

func ensureExplicitChatEffort(body map[string]any, model string, reasoning map[string]any) {
	if !strings.EqualFold(strings.TrimSpace(model), "glm-5.1") {
		return
	}
	if thinking, ok := body["thinking"].(map[string]any); ok {
		if strings.EqualFold(strings.TrimSpace(fmt.Sprint(thinking["type"])), "disabled") {
			delete(body, "thinking")
		}
	}
	key := "reasoning_effort"
	if _, exists := body["reasoning_effort"]; !exists {
		if _, ok := body["reasoningEffort"]; ok {
			key = "reasoningEffort"
		}
	}
	if value, ok := body[key].(string); ok && strings.TrimSpace(value) != "" &&
		!chatIsThinkingOff(value) {
		return
	}
	chosen := chatFixedEffort(reasoning)
	if chosen == "" {
		chosen = chatDefaultEffort(reasoning)
	}
	if chosen == "" {
		chosen = "medium"
	}
	body[key] = chosen
}

func chatFixedEffort(reasoning map[string]any) string {
	if reasoning == nil {
		return ""
	}
	if len(chatStringList(reasoning["supportedEfforts"])) > 0 {
		return ""
	}
	value, _ := reasoning["effort"].(string)
	return strings.TrimSpace(value)
}

func cloneMap(source map[string]any) map[string]any {
	if source == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

// blockedAccounts returns the accounts a per-API-key allow-list excludes.
func blockedAccounts(accounts []*Account, allowed []string) map[string]bool {
	if len(allowed) == 0 {
		return nil
	}
	permitted := make(map[string]bool, len(allowed))
	for _, uid := range allowed {
		permitted[uid] = true
	}
	blocked := make(map[string]bool)
	for _, account := range accounts {
		if account == nil {
			continue
		}
		uid := accountUID(account)
		if uid != "" && !permitted[uid] {
			blocked[uid] = true
		}
	}
	return blocked
}

func cloneExclude(source map[string]bool) map[string]bool {
	out := make(map[string]bool, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
