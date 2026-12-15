package raccoon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// oauthSession is one browser authorization attempt. State and code never
// enter the public poll payload; only the panel session id is exposed.
type oauthSession struct {
	ID        string
	State     string
	Port      int
	CreatedAt time.Time
	Status    string
	Message   string
	AuthURL   string
	Account   map[string]any
}

func authorizePageURL() string {
	if value := strings.TrimSpace(os.Getenv("WB_RACCOON_AUTHORIZE_URL")); value != "" {
		return value
	}
	return "https://xiaohuanxiong.com/authorize"
}

func oauthAuthURL(port int, state string) string {
	return fmt.Sprintf(
		"%s?login_source=desktop&appname=办公小浣熊客户端&desktop_callback=loopback&redirect=http://127.0.0.1:%d/auth/callback&state=%s",
		authorizePageURL(), port, state,
	)
}

func randomHex(size int) (string, error) {
	raw := make([]byte, size)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func stateMatches(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func (p *Provider) gcOAuthLocked(now time.Time) {
	for id, session := range p.oauthSessions {
		if now.Sub(session.CreatedAt) > OAuthTTLSeconds*time.Second {
			delete(p.oauthSessions, id)
		}
	}
}

func (p *Provider) oauthStart(port int) (map[string]any, *adminError) {
	if port < 1024 || port > 65535 {
		return nil, badRequest("gateway port must be between 1024 and 65535")
	}

	now := p.nowTime()
	state, err := randomHex(oauthStateBytes)
	if err != nil {
		return nil, serverError("raccoon: cannot create OAuth session")
	}
	sessionID, err := randomHex(oauthIDBytes)
	if err != nil {
		return nil, serverError("raccoon: cannot create OAuth session")
	}

	p.oauthMu.Lock()
	defer p.oauthMu.Unlock()
	p.gcOAuthLocked(now)
	for len(p.oauthSessions) >= OAUTHMaxSessions {
		var oldest *oauthSession
		for _, candidate := range p.oauthSessions {
			if candidate.Status != "pending" {
				continue
			}
			if oldest == nil || candidate.CreatedAt.Before(oldest.CreatedAt) {
				oldest = candidate
			}
		}
		if oldest == nil {
			return nil, badRequest("OAuth 会话过多：请稍后重试或等待现有授权结束")
		}
		delete(p.oauthSessions, oldest.ID)
	}
	for {
		if _, exists := p.oauthSessions[sessionID]; !exists {
			break
		}
		sessionID, err = randomHex(oauthIDBytes)
		if err != nil {
			return nil, serverError("raccoon: cannot create OAuth session")
		}
	}
	for {
		collision := false
		for _, candidate := range p.oauthSessions {
			if stateMatches(candidate.State, state) {
				collision = true
				break
			}
		}
		if !collision {
			break
		}
		state, err = randomHex(oauthStateBytes)
		if err != nil {
			return nil, serverError("raccoon: cannot create OAuth session")
		}
	}

	authURL := oauthAuthURL(port, state)
	session := &oauthSession{
		ID:        sessionID,
		State:     state,
		Port:      port,
		CreatedAt: now,
		Status:    "pending",
		Message:   "等待浏览器完成授权…",
		AuthURL:   authURL,
	}
	p.oauthSessions[sessionID] = session
	return map[string]any{
		"ok":         true,
		"session_id": sessionID,
		"auth_url":   authURL,
		"expires_in": OAuthTTLSeconds,
		"message":    "请在浏览器打开授权链接，完成后等待自动检测",
	}, nil
}

func (p *Provider) oauthPublicLocked(session *oauthSession) map[string]any {
	status := session.Status
	if status == "exchanging" {
		status = "pending"
	}
	remaining := OAuthTTLSeconds*time.Second - p.nowTime().Sub(session.CreatedAt)
	expires := int(remaining / time.Second)
	if expires < 0 {
		expires = 0
	}
	out := map[string]any{
		"ok":         status != "error",
		"status":     status,
		"message":    session.Message,
		"session_id": session.ID,
		"auth_url":   session.AuthURL,
		"expires_in": expires,
	}
	if session.Account != nil {
		account := make(map[string]any, len(session.Account))
		for key, value := range session.Account {
			account[key] = value
		}
		out["account"] = account
	}
	return out
}

func (p *Provider) oauthPoll(sessionID string) (map[string]any, *adminError) {
	now := p.nowTime()
	p.oauthMu.Lock()
	defer p.oauthMu.Unlock()
	p.gcOAuthLocked(now)
	session := p.oauthSessions[strings.TrimSpace(sessionID)]
	if session == nil {
		return nil, &adminError{
			Status:  http.StatusConflict,
			Type:    "invalid_request_error",
			Message: "OAuth session not found or expired; start again",
		}
	}
	return p.oauthPublicLocked(session), nil
}

func (p *Provider) findOAuthSession(sessionID string) *oauthSession {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	now := p.nowTime()
	p.oauthMu.Lock()
	defer p.oauthMu.Unlock()
	p.gcOAuthLocked(now)
	return p.oauthSessions[sessionID]
}

func (p *Provider) findPendingOAuthState(state string) *oauthSession {
	state = strings.TrimSpace(state)
	if state == "" {
		return nil
	}
	now := p.nowTime()
	p.oauthMu.Lock()
	defer p.oauthMu.Unlock()
	p.gcOAuthLocked(now)
	for _, session := range p.oauthSessions {
		if session.Status == "pending" && stateMatches(session.State, state) {
			return session
		}
	}
	return nil
}

// claimOAuthSession atomically consumes one pending session. The state is
// single-use: a replay against a done/error/exchanging session returns nil.
func (p *Provider) claimOAuthSession(sessionID, state string) *oauthSession {
	now := p.nowTime()
	p.oauthMu.Lock()
	defer p.oauthMu.Unlock()
	p.gcOAuthLocked(now)

	var session *oauthSession
	if sessionID = strings.TrimSpace(sessionID); sessionID != "" {
		session = p.oauthSessions[sessionID]
	} else {
		state = strings.TrimSpace(state)
		if state == "" {
			return nil
		}
		for _, candidate := range p.oauthSessions {
			if candidate.Status == "pending" && stateMatches(candidate.State, state) {
				session = candidate
				break
			}
		}
	}
	if session == nil || session.Status != "pending" {
		return nil
	}
	if state != "" && !stateMatches(session.State, state) {
		return nil
	}
	session.Status = "exchanging"
	return session
}

func (p *Provider) oauthDone(session *oauthSession, uid, nickname string) {
	p.oauthMu.Lock()
	defer p.oauthMu.Unlock()
	session.Status = "done"
	session.Message = "登录成功：" + nickname
	session.Account = map[string]any{"uid": uid, "nickname": nickname}
}

func (p *Provider) oauthFailed(session *oauthSession, message string) {
	if message == "" {
		message = "OAuth exchange failed"
	}
	p.oauthMu.Lock()
	defer p.oauthMu.Unlock()
	session.Status = "error"
	session.Message = truncateRunes(message, 500)
}

func redactOAuthError(message string, secrets ...string) string {
	if strings.TrimSpace(message) == "" {
		return "OAuth exchange failed"
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		message = strings.ReplaceAll(message, secret, "<redacted>")
	}
	return truncateRunes(redactText(message, secrets...), 500)
}

// exchangeOAuthSession redeems code, saves and enables the account, and
// publishes the result on the session. Failures are stored redacted.
func (p *Provider) exchangeOAuthSession(ctx context.Context, session *oauthSession, code string) *adminError {
	account, failure := p.exchangeCode(ctx, code)
	if failure != nil {
		message := redactOAuthError(failure.Message, code, session.State)
		p.oauthFailed(session, message)
		failure.Message = message
		return failure
	}
	view := account.View()
	nickname := view.Nickname
	if nickname == "" {
		nickname = view.UID
	}
	p.oauthDone(session, view.UID, nickname)
	return nil
}

func (p *Provider) exchangeCode(ctx context.Context, code string) (*Account, *adminError) {
	if ctx == nil {
		ctx = context.Background()
	}
	code = cleanToken(code)
	if code == "" {
		return nil, badRequest("authorization code is required")
	}
	client := p.currentHTTPClient()
	if client == nil {
		return nil, serverError("raccoon: login http client is not configured")
	}
	body, err := json.Marshal(map[string]string{"authorization_code": code})
	if err != nil {
		return nil, serverError("raccoon: cannot build exchange request")
	}
	loginHeaders := http.Header{"Accept": {"application/json"}}
	loginHeaders.Set("User-Agent", raccoonUserAgent())
	payload, err := client.DoJSON(
		ctx, http.MethodPost, LoginPath, loginHeaders,
		body, "", code,
	)
	if err != nil {
		failure := adminErrorFrom(err)
		failure.Message = redactOAuthError(failure.Message, code)
		return nil, failure
	}
	auth, failure := authFromPayload(payload, p.nowTime())
	if failure != nil {
		failure.Message = redactOAuthError(failure.Message, code)
		return nil, failure
	}
	account, err := p.finishLogin(ctx, auth)
	if err != nil {
		return nil, importAdminError(err)
	}
	return account, nil
}

// finishLogin enriches a fresh credential with the authoritative upstream
// profile (including the IAM-confirm retry), saves and enables the account, and
// best-effort binds a trusted device. A profile or bind failure never rejects
// otherwise usable credentials.
func (p *Provider) finishLogin(ctx context.Context, auth Auth) (*Account, error) {
	auth = p.enrichLoginAuth(ctx, auth)
	account, err := p.saveAndEnable(auth)
	if err != nil {
		return nil, err
	}
	if account.View().DeviceBound != "bound" {
		_, _ = p.bindTrustedDevice(ctx, account)
	}
	return account, nil
}

// enrichLoginAuth calls /user_info, confirms a fresh IAM ticket once, and
// applies the numeric UID/nickname/device state. Non-auth failures are ignored
// so an offline profile endpoint cannot block a credential import.
func (p *Provider) enrichLoginAuth(ctx context.Context, auth Auth) Auth {
	info, err := p.fetchUserInfo(ctx, auth.AccessToken)
	if err != nil {
		if !isIAMConfirmRequired(err) {
			return auth
		}
		if confirmErr := p.confirmIAM(ctx, auth.AccessToken); confirmErr != nil {
			return auth
		}
		info, err = p.fetchUserInfo(ctx, auth.AccessToken)
		if err != nil {
			return auth
		}
	}
	if uid := loginText(info, "id", "user_id", "uid"); uid != "" {
		auth.UID = uid
	}
	if nickname := loginText(info, "name", "nickname", "office_org_name"); nickname != "" {
		auth.OfficeOrgName = nickname
	}
	if org := loginText(info, "office_org_name", "org_code"); org != "" && auth.OfficeOrgName == "" {
		auth.OfficeOrgName = org
	}
	if trusted, ok := info["trusted_device"].(map[string]any); ok {
		state := strings.TrimSpace(pointsText(trusted["device_bind_state"]))
		if state == "" {
			if bound, ok := trusted["bound"].(bool); ok {
				if bound {
					state = "bound"
				} else {
					state = "unbound"
				}
			}
		}
		if state != "" {
			auth.DeviceBound = state
		}
	}
	return auth
}

func (p *Provider) fetchUserInfo(ctx context.Context, token string) (map[string]any, error) {
	token = cleanToken(token)
	if token == "" {
		return nil, errors.New("raccoon: user_info requires an access token")
	}
	client := p.currentHTTPClient()
	if client == nil {
		return nil, errors.New("raccoon: http client is not configured")
	}
	headers := http.Header{"Accept": {"application/json"}}
	headers.Set("User-Agent", raccoonUserAgent())
	headers.Set("Authorization", "Bearer "+token)
	payload, err := client.DoJSON(ctx, http.MethodGet, UserInfoPath, headers, nil, "", token)
	if err != nil {
		return nil, err
	}
	if code := strings.TrimSpace(pointsText(payload["code"])); code != "" && code != "0" {
		return nil, &APIError{
			Kind: KindBadRequest, Status: http.StatusOK, Code: code,
			Message: "user_info rejected",
		}
	}
	if data, ok := payload["data"].(map[string]any); ok {
		return data, nil
	}
	return payload, nil
}

func (p *Provider) confirmIAM(ctx context.Context, token string) error {
	token = cleanToken(token)
	if token == "" {
		return errors.New("raccoon: iam confirm requires an access token")
	}
	client := p.currentHTTPClient()
	if client == nil {
		return errors.New("raccoon: http client is not configured")
	}
	headers := http.Header{"Accept": {"application/json"}}
	headers.Set("User-Agent", raccoonUserAgent())
	headers.Set("Authorization", "Bearer "+token)
	_, err := client.DoJSON(ctx, http.MethodPost, IAMConfirmPath, headers, []byte(`{}`), "", token)
	return err
}

// isIAMConfirmRequired recognizes the upstream 200901 fresh-IAM signal in both
// the structured code and the message fallback.
func isIAMConfirmRequired(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr == nil {
		return false
	}
	if strings.TrimSpace(apiErr.Code) == "200901" {
		return true
	}
	text := strings.ToLower(apiErr.Message)
	return strings.Contains(text, "200901") ||
		strings.Contains(text, "iam_confirm") ||
		strings.Contains(text, "iam confirm")
}

func loginText(payload map[string]any, keys ...string) string {
	if payload == nil {
		return ""
	}
	for _, key := range keys {
		if value, ok := payload[key]; ok {
			if text := strings.TrimSpace(pointsText(value)); text != "" {
				return text
			}
		}
	}
	return ""
}

// normalizeImportValue accepts the dashboard's {"input": "..."} envelope, a
// bare JSON string, or a full auth object.
func normalizeImportValue(value any) (map[string]any, string, *adminError) {
	switch typed := value.(type) {
	case nil:
		return map[string]any{}, "", nil
	case string:
		return nil, strings.TrimSpace(typed), nil
	case map[string]any:
		// A full auth object may legitimately carry a string `code` (for
		// example "0"). Only treat the envelope keys as a raw paste value when
		// the object itself does not already hold credentials.
		if !importPayloadHasCredentials(typed) {
			for _, key := range []string{"input", "text", "callback_url", "callback", "code"} {
				if raw, ok := typed[key].(string); ok && strings.TrimSpace(raw) != "" {
					return typed, strings.TrimSpace(raw), nil
				}
			}
		}
		return typed, "", nil
	default:
		return nil, "", badRequest("expected a JSON object")
	}
}

// importPayloadHasCredentials reports whether an import object already carries
// a token or a nested auth/data object. Such payloads are full credentials, not
// a {"input": "..."} envelope, even when they also contain a `code` field.
func importPayloadHasCredentials(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	for _, key := range []string{
		"access_token", "accessToken", "token", "auth_token",
		"refresh_token", "refreshToken", "refresh",
	} {
		if value, ok := payload[key]; ok && strings.TrimSpace(pointsText(value)) != "" {
			return true
		}
	}
	for _, key := range []string{"auth", "data"} {
		if nested, ok := payload[key].(map[string]any); ok && importPayloadHasCredentials(nested) {
			return true
		}
	}
	return false
}

// parseImportCallback recognizes the office-raccoon and loopback callback URL
// shapes plus a bare ac_ authorization code. The strict loopback validator is
// still used by the OAuth session callback; paste import is user-initiated and
// accepts the official callback path on any host.
func parseImportCallback(raw string) (code, state string, ok bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", "", false
	}
	if index := strings.IndexAny(text, "\r\n"); index >= 0 {
		text = strings.TrimSpace(text[:index])
	}
	if strings.HasPrefix(text, "ac_") && !strings.Contains(text, "://") && !strings.Contains(text, "?") {
		return text, "", true
	}
	parsed, err := url.Parse(text)
	if err != nil {
		return "", "", false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "office-raccoon":
		if !strings.EqualFold(parsed.Host, "auth") || parsed.Path != "/callback" {
			return "", "", false
		}
	case "http", "https":
		if parsed.Path != "/auth/callback" {
			return "", "", false
		}
	default:
		return "", "", false
	}
	query := parsed.Query()
	code = cleanToken(query.Get("code"))
	if code == "" {
		code = cleanToken(query.Get("authorization_code"))
	}
	state = strings.TrimSpace(query.Get("state"))
	return code, state, code != ""
}

func importPick(payload map[string]any, keys ...string) string {
	sources := make([]map[string]any, 0, 4)
	sources = append(sources, payload)
	if nested, ok := payload["auth"].(map[string]any); ok {
		sources = append(sources, nested)
		if data, ok := nested["data"].(map[string]any); ok {
			sources = append(sources, data)
		}
	}
	if data, ok := payload["data"].(map[string]any); ok {
		sources = append(sources, data)
	}
	for _, key := range keys {
		for _, source := range sources {
			value, ok := source[key]
			if !ok {
				continue
			}
			if text := strings.TrimSpace(pointsText(value)); text != "" {
				return text
			}
		}
	}
	return ""
}

// importCredentials implements the panel paste import: full auth JSON, a
// callback URL, a bare ac_ code, a bare JWT/access token, or a refresh_token
// that is exchanged before the account is saved.
func (p *Provider) importCredentials(ctx context.Context, value any) (map[string]any, *adminError) {
	if ctx == nil {
		ctx = context.Background()
	}
	payload, raw, failure := normalizeImportValue(value)
	if failure != nil {
		return nil, failure
	}
	if raw != "" && (strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[")) {
		var parsed any
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			return nil, badRequest("invalid JSON body")
		}
		switch typed := parsed.(type) {
		case map[string]any:
			payload = typed
			raw = ""
		case string:
			raw = strings.TrimSpace(typed)
		default:
			return nil, badRequest("expected a JSON object")
		}
	}
	if raw != "" {
		if code, _, ok := parseImportCallback(raw); ok {
			account, failure := p.exchangeCode(ctx, code)
			if failure != nil {
				return nil, failure
			}
			return importResult(account, "授权码导入成功："+account.View().Nickname), nil
		}
		payload = map[string]any{"access_token": cleanToken(raw)}
	}
	if payload == nil {
		payload = map[string]any{}
	}

	access := cleanToken(importPick(payload, "access_token", "accessToken", "token", "auth_token"))
	refresh := cleanToken(importPick(payload, "refresh_token", "refreshToken", "refresh"))
	if access == "" && refresh == "" {
		return nil, badRequest("access_token / refresh_token, account JSON, or authorization callback URL is required")
	}
	if access == "" {
		updated, failure := p.exchangeRefreshToken(ctx, refresh)
		if failure != nil {
			return nil, failure
		}
		account, err := p.finishLogin(ctx, updated)
		if err != nil {
			return nil, importAdminError(err)
		}
		return importResult(account, "导入成功："+account.View().Nickname), nil
	}

	authPayload := payload
	if nested, ok := payload["auth"].(map[string]any); ok {
		authPayload = nested
	}
	auth, failure := authFromPayload(authPayload, p.nowTime())
	if failure != nil {
		return nil, failure
	}
	account, err := p.finishLogin(ctx, auth)
	if err != nil {
		return nil, importAdminError(err)
	}
	return importResult(account, "导入成功："+account.View().Nickname), nil
}

func (p *Provider) exchangeRefreshToken(ctx context.Context, refresh string) (Auth, *adminError) {
	refresh = cleanToken(refresh)
	if refresh == "" {
		return Auth{}, badRequest("refresh_token is required")
	}
	p.apiMu.RLock()
	manager := p.tokenManager
	p.apiMu.RUnlock()
	if manager == nil {
		return Auth{}, serverError("raccoon: token manager is not configured")
	}
	updated, err := manager.requestRefresh(ctx, &Account{}, Auth{RefreshToken: refresh})
	if err != nil {
		return Auth{}, adminErrorFrom(err)
	}
	return updated, nil
}

func importResult(account *Account, message string) map[string]any {
	view := account.View()
	if strings.TrimSpace(message) == "" {
		message = "导入成功：" + view.Nickname
	}
	return map[string]any{
		"ok":      true,
		"uid":     view.UID,
		"account": view,
		"enabled": true,
		"message": message,
	}
}

// authFromPayload normalizes a flat auth.json or a login/refresh response.
// The nested "data" object wins, token names accept access_token/token/
// auth_token, Bearer prefixes are stripped, and an access token is required.
func authFromPayload(payload map[string]any, now time.Time) (Auth, *adminError) {
	if payload == nil {
		return Auth{}, badRequest("auth payload must be an object")
	}
	source := make(map[string]any, len(payload))
	for key, value := range payload {
		source[key] = value
	}
	if data, ok := payload["data"].(map[string]any); ok {
		for key, value := range data {
			source[key] = value
		}
	}

	access := cleanToken(pointsText(source["access_token"]))
	if access == "" {
		access = cleanToken(pointsText(source["accessToken"]))
	}
	if access == "" {
		access = cleanToken(pointsText(source["token"]))
	}
	if access == "" {
		access = cleanToken(pointsText(source["auth_token"]))
	}
	if access == "" {
		return Auth{}, badRequest("auth payload requires access_token")
	}

	tokenType := strings.TrimSpace(pointsText(source["token_type"]))
	if tokenType == "" {
		tokenType = "Bearer"
	}
	refresh := cleanToken(pointsText(source["refresh_token"]))
	if refresh == "" {
		refresh = cleanToken(pointsText(source["refreshToken"]))
	}
	if refresh == "" {
		refresh = cleanToken(pointsText(source["refresh"]))
	}
	if !hasValidRefreshToken(access, refresh) {
		refresh = ""
	}
	auth := Auth{
		AccessToken:     access,
		RefreshToken:    refresh,
		TokenType:       tokenType,
		OfficeIdentity:  strings.TrimSpace(pointsText(source["office_identity"])),
		OfficeOrgName:   strings.TrimSpace(pointsText(source["office_org_name"])),
		OfficeOrgRole:   strings.TrimSpace(pointsText(source["office_org_role"])),
		SessionCapped:   pointsTruthy(source["session_capped"]),
		DeviceBound:     strings.TrimSpace(pointsText(source["device_bound"])),
		ClientDeviceID:  strings.TrimSpace(pointsText(source["client_device_id"])),
		DeviceBoundAt:   strings.TrimSpace(pointsText(source["device_bound_at"])),
		DeviceCheckedAt: strings.TrimSpace(pointsText(source["device_checked_at"])),
		UpdatedAt:       now.Unix(),
		ExpiresAt:       expiresAtFromAccessToken(access),
	}
	proxySlot := strings.TrimSpace(pointsText(source["proxySlot"]))
	if proxySlot == "" {
		proxySlot = strings.TrimSpace(pointsText(source["proxy_slot"]))
	}
	if proxySlot != "" {
		auth.ProxySlot = proxySlot
	}
	auth.UID = auth.uidFromCredentials()
	if auth.UID == "" {
		return Auth{}, badRequest("auth payload requires a uid")
	}
	return auth, nil
}

// parseLoopbackCallback validates a manually pasted callback URL. Only the
// official GET path is accepted; the legacy /raccoon/oauth/callback path is
// rejected rather than reintroduced.
func parseLoopbackCallback(raw string) (*url.URL, int, *adminError) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, 0, badRequest("invalid callback URL")
	}
	if !strings.EqualFold(parsed.Scheme, "http") {
		return nil, 0, badRequest("callback URL must use http")
	}
	if parsed.User != nil {
		return nil, 0, badRequest("callback URL must not contain credentials")
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return nil, 0, badRequest("callback URL must point at loopback")
	}
	if parsed.Path != "/auth/callback" {
		return nil, 0, badRequest("callback URL path must be /auth/callback")
	}
	portText := parsed.Port()
	if portText == "" {
		return nil, 0, badRequest("callback URL must include the gateway port")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, 0, badRequest("callback URL has an invalid port")
	}
	return parsed, port, nil
}

func callbackHTML(message string) string {
	return `<!doctype html><meta charset="utf-8"><body style="font-family:sans-serif;padding:32px;line-height:1.7">` +
		"<h3>" + html.EscapeString(message) + "</h3></body>"
}

func (p *Provider) oauthCallbackGET(ctx context.Context, query url.Values) (int, string) {
	state := strings.TrimSpace(query.Get("state"))
	code := cleanToken(query.Get("code"))
	if state == "" {
		return http.StatusBadRequest, callbackHTML("回调缺少 state，请回到看板重新发起授权。")
	}
	session := p.findPendingOAuthState(state)
	if session == nil {
		return http.StatusBadRequest, callbackHTML("登录会话不存在或已过期，请回到看板重新发起。")
	}
	if code == "" {
		return http.StatusBadRequest, callbackHTML("登录失败：回调缺少 code。")
	}
	claimed := p.claimOAuthSession("", state)
	if claimed == nil {
		return http.StatusBadRequest, callbackHTML("登录会话不存在或已过期，请回到看板重新发起。")
	}
	if failure := p.exchangeOAuthSession(ctx, claimed, code); failure != nil {
		return http.StatusBadRequest, callbackHTML("登录失败：" + failure.Message)
	}
	return http.StatusOK, callbackHTML("Raccoon 登录成功，可以关闭此页面。")
}

func (p *Provider) oauthCallback(
	ctx context.Context,
	sessionID, callbackURL, code, state string,
) (map[string]any, *adminError) {
	sessionID = strings.TrimSpace(sessionID)
	callbackURL = strings.TrimSpace(callbackURL)
	code = cleanToken(code)
	state = strings.TrimSpace(state)

	var parsed *url.URL
	callbackPort := 0
	urlState := ""
	if callbackURL != "" {
		var failure *adminError
		parsed, callbackPort, failure = parseLoopbackCallback(callbackURL)
		if failure != nil {
			return nil, failure
		}
		query, err := url.ParseQuery(parsed.RawQuery)
		if err != nil {
			return nil, badRequest("invalid callback URL")
		}
		urlState = strings.TrimSpace(query.Get("state"))
		urlCode := cleanToken(query.Get("code"))
		if urlState == "" {
			return nil, badRequest("callback URL is missing state")
		}
		if state != "" && !stateMatches(state, urlState) {
			return nil, badRequest("callback state does not match the session")
		}
		state = urlState
		if code == "" {
			code = urlCode
		}
	}

	var session *oauthSession
	switch {
	case sessionID != "":
		session = p.findOAuthSession(sessionID)
		if session == nil {
			return nil, &adminError{
				Status: http.StatusConflict, Type: "invalid_request_error",
				Message: "OAuth session not found or expired; start again",
			}
		}
	case state != "":
		session = p.findPendingOAuthState(state)
		if session == nil {
			return nil, &adminError{
				Status: http.StatusConflict, Type: "invalid_request_error",
				Message: "OAuth session not found or expired; start again",
			}
		}
		sessionID = session.ID
	default:
		return nil, badRequest("session_id or state is required")
	}

	if parsed != nil {
		if callbackPort != session.Port {
			return nil, badRequest("callback port does not match the authorization session")
		}
		if !stateMatches(urlState, session.State) {
			return nil, badRequest("callback state does not match the session")
		}
	}
	if state != "" && !stateMatches(state, session.State) {
		return nil, badRequest("callback state does not match the session")
	}
	if code == "" {
		return nil, badRequest("callback is missing code")
	}

	claimed := p.claimOAuthSession(sessionID, session.State)
	if claimed == nil {
		return nil, &adminError{
			Status: http.StatusConflict, Type: "invalid_request_error",
			Message: "OAuth session is no longer pending; start a new authorization",
		}
	}
	if failure := p.exchangeOAuthSession(ctx, claimed, code); failure != nil {
		return nil, failure
	}
	p.oauthMu.Lock()
	result := p.oauthPublicLocked(claimed)
	p.oauthMu.Unlock()
	return result, nil
}
