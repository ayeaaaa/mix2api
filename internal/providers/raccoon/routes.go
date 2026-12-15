package raccoon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const maxAdminBodyBytes = 8 << 20

// adminError is the v1-compatible provider error used by the admin surface.
type adminError struct {
	Status  int
	Type    string
	Message string
}

func (e *adminError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func badRequest(message string) *adminError {
	return &adminError{Status: http.StatusBadRequest, Type: "invalid_request_error", Message: message}
}

func serverError(message string) *adminError {
	return &adminError{Status: http.StatusInternalServerError, Type: "server_error", Message: message}
}

func adminErrorFrom(err error) *adminError {
	if err == nil {
		return serverError("raccoon: unknown error")
	}
	if errors.Is(err, ErrAccountNotFound) || errors.Is(err, ErrAccountDeleted) {
		return &adminError{
			Status: http.StatusNotFound, Type: "invalid_request_error", Message: "account not found",
		}
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		status := http.StatusBadGateway
		errType := "invalid_request_error"
		switch apiErr.Kind {
		case KindBadRequest:
			status = http.StatusBadRequest
		case KindAuth:
			status = http.StatusBadGateway
		case KindNotFound:
			status = http.StatusConflict
		case KindRateLimited:
			status = http.StatusTooManyRequests
			errType = "rate_limit_error"
		case KindUnavailable:
			status = http.StatusServiceUnavailable
		case KindUpstream:
			status = http.StatusBadGateway
		case KindTransient:
			if apiErr.Status == 0 {
				// A transport/network failure has no upstream HTTP response;
				// v1 maps RaccoonUnavailable to 503, not a bad gateway.
				status = http.StatusServiceUnavailable
			} else {
				status = http.StatusBadGateway
			}
		}
		message := safeRaccoonError(err)
		return &adminError{Status: status, Type: errType, Message: message}
	}
	return &adminError{
		Status: http.StatusBadGateway, Type: "invalid_request_error",
		Message: safeRaccoonError(err),
	}
}

// safeRaccoonError is the single formatter for panel/overview/keepalive/test/
// grant/credits messages. Provider APIError messages are already redacted, but
// local filesystem/programming errors are not: never echo them. Callers log the
// raw error server-side if they need diagnostics.
func safeRaccoonError(err error) string {
	if err == nil {
		return "raccoon: request failed"
	}
	var adminErr *adminError
	if errors.As(err, &adminErr) && adminErr != nil {
		if message := strings.TrimSpace(adminErr.Message); message != "" {
			return message
		}
		return "raccoon: request failed"
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		if message := strings.TrimSpace(apiErr.Message); message != "" {
			return message
		}
		return "raccoon: upstream request failed"
	}
	switch {
	case errors.Is(err, ErrAccountNotFound), errors.Is(err, ErrAccountDeleted):
		return "account not found"
	case errors.Is(err, ErrAuthPathCollision):
		return "raccoon: auth file belongs to a different account"
	}
	// Keep the raw local/provider detail server-side only; the wire response
	// must not reveal absolute paths or permission errors.
	log.Printf("raccoon: internal error: %v", err)
	return "raccoon: request failed"
}

// importAdminError maps auth-file transaction failures without exposing
// filesystem paths. A sanitized filename collision is a conflict, not an
// upstream gateway error.
func importAdminError(err error) *adminError {
	if errors.Is(err, ErrAuthPathCollision) {
		return &adminError{
			Status: http.StatusConflict, Type: "invalid_request_error",
			Message: "raccoon: auth file belongs to a different account",
		}
	}
	if errors.Is(err, ErrAccountDeleted) {
		return &adminError{
			Status: http.StatusConflict, Type: "invalid_request_error",
			Message: "raccoon: account is no longer available",
		}
	}
	return &adminError{
		Status: http.StatusBadGateway, Type: "invalid_request_error",
		Message: "raccoon: import failed",
	}
}

func accountActionError(err error) *adminError {
	if errors.Is(err, ErrAccountNotFound) || errors.Is(err, ErrAccountDeleted) {
		return &adminError{
			Status: http.StatusNotFound, Type: "invalid_request_error", Message: "account not found",
		}
	}
	if errors.Is(err, ErrAuthPathCollision) {
		return &adminError{
			Status: http.StatusConflict, Type: "invalid_request_error",
			Message: "raccoon: auth file belongs to a different account",
		}
	}
	return &adminError{Status: http.StatusInternalServerError, Type: "server_error", Message: "account action failed"}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		body := []byte(`{"error":{"message":"response encoding failed","type":"server_error","code":500}}`)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(body)
		return
	}
	body := bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeAdminError(w http.ResponseWriter, failure *adminError) {
	if failure == nil {
		failure = serverError("raccoon: request failed")
	}
	status := failure.Status
	if status == 0 {
		status = http.StatusBadGateway
	}
	errType := failure.Type
	if errType == "" {
		errType = "invalid_request_error"
	}
	message := failure.Message
	if message == "" {
		message = "raccoon: request failed"
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"code":    status,
		},
	})
}

func readAdminPayload(w http.ResponseWriter, r *http.Request) (map[string]any, *adminError) {
	if r == nil || r.Body == nil {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAdminBodyBytes))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		if errors.Is(err, io.EOF) {
			return map[string]any{}, nil
		}
		return nil, badRequest("invalid JSON body")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, badRequest("invalid JSON body")
	}
	if value == nil {
		return nil, badRequest("expected a JSON object")
	}
	payload, ok := value.(map[string]any)
	if !ok {
		return nil, badRequest("expected a JSON object")
	}
	return payload, nil
}

func payloadText(value any) string {
	return strings.TrimSpace(pointsText(value))
}

// readImportValue accepts the paste import's JSON object or bare JSON string.
// Other admin routes keep the stricter object-only reader.
func readImportValue(w http.ResponseWriter, r *http.Request) (any, *adminError) {
	if r == nil || r.Body == nil {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAdminBodyBytes))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		if errors.Is(err, io.EOF) {
			return map[string]any{}, nil
		}
		return nil, badRequest("invalid JSON body")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, badRequest("invalid JSON body")
	}
	switch value.(type) {
	case nil:
		return map[string]any{}, nil
	case map[string]any, string:
		return value, nil
	default:
		return nil, badRequest("expected a JSON object")
	}
}

func forceFromQuery(r *http.Request) bool {
	if r == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("force"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func (p *Provider) handleOAuthStart(w http.ResponseWriter, r *http.Request) {
	if _, failure := readAdminPayload(w, r); failure != nil {
		writeAdminError(w, failure)
		return
	}
	port := p.listenerPort()
	if port < 1024 || port > 65535 {
		writeAdminError(w, badRequest("gateway port must be between 1024 and 65535"))
		return
	}
	result, failure := p.oauthStart(port)
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// RouteNotFoundMessage is an optional hint consumed by the generic API route
// adapter so an unknown platform path answers with provider semantics.
func (p *Provider) RouteNotFoundMessage() string {
	return "unknown raccoon endpoint"
}

// Routes returns the complete v1 admin/OAuth route list. Panel authentication
// is declared through AuthPanel and enforced by the API middleware; the OAuth
// browser callback is public and validates its own state.
func (p *Provider) Routes() []providers.Route {
	panel := providers.AuthPanel
	return []providers.Route{
		{Method: http.MethodGet, Path: "/raccoon/overview", Auth: panel, Handler: p.handleOverview},
		{Method: http.MethodGet, Path: "/raccoon/accounts", Auth: panel, Handler: p.handleAccounts},
		{Method: http.MethodPost, Path: "/raccoon/accounts/import", Auth: panel, Handler: p.handleImport},
		{Method: http.MethodPost, Path: "/raccoon/accounts/enable", Auth: panel, Handler: p.handleAccountAction("enable")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/disable", Auth: panel, Handler: p.handleAccountAction("disable")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/delete", Auth: panel, Handler: p.handleAccountAction("delete")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/clear-cooldown", Auth: panel, Handler: p.handleAccountAction("clear-cooldown")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/proxy", Auth: panel, Handler: p.handleAccountAction("proxy")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/note", Auth: panel, Handler: p.handleAccountAction("note")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/tasks", Auth: panel, Handler: p.handleAccountAction("tasks")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/test", Auth: panel, Handler: p.handleAccountAction("test")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/bind-device", Auth: panel, Handler: p.handleBindDevice},
		{Method: http.MethodPost, Path: "/raccoon/accounts/grant-desktop", Auth: panel, Handler: p.handleAccountAction("grant-desktop")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/grant-mobile", Auth: panel, Handler: p.handleAccountAction("grant-mobile")},
		{Method: http.MethodPost, Path: "/raccoon/accounts/daily-active", Auth: panel, Handler: p.handleAccountAction("daily-active")},
		{Method: http.MethodPost, Path: "/raccoon/credits/refresh", Auth: panel, Handler: p.handleCreditsRefresh},
		{Method: http.MethodPost, Path: "/raccoon/keepalive", Auth: panel, Handler: p.handleKeepalive},
		{Method: http.MethodPost, Path: "/raccoon/models/refresh", Auth: panel, Handler: p.handleModelsRefresh},
		{Method: http.MethodPost, Path: "/raccoon/test", Auth: panel, Handler: p.handleConnectionTest},
		{Method: http.MethodPost, Path: "/raccoon/accounts/oauth/start", Auth: panel, Handler: p.handleOAuthStart},
		{Method: http.MethodPost, Path: "/raccoon/accounts/oauth/poll", Auth: panel, Handler: p.handleOAuthPoll},
		{Method: http.MethodPost, Path: "/raccoon/accounts/oauth/callback", Auth: panel, Handler: p.handleOAuthCallback},
		{Method: http.MethodGet, Path: "/auth/callback", Auth: providers.AuthNone, Handler: p.handleCallbackGET},
	}
}

func (p *Provider) handleOverview(w http.ResponseWriter, r *http.Request) {
	value, err := p.Overview(r.Context(), forceFromQuery(r))
	if err != nil {
		writeAdminError(w, adminErrorFrom(err))
		return
	}
	writeJSON(w, http.StatusOK, value)
}

func (p *Provider) handleAccounts(w http.ResponseWriter, r *http.Request) {
	value, err := p.Overview(r.Context(), false)
	if err != nil {
		writeAdminError(w, adminErrorFrom(err))
		return
	}
	overview, _ := value.(map[string]any)
	writeJSON(w, http.StatusOK, map[string]any{
		"provider": ProviderID,
		"accounts": overview["accounts"],
		"stats":    overview["stats"],
		"models":   overview["models"],
		"base_url": overview["base_url"],
		"health":   overview["health"],
	})
}

func (p *Provider) handleImport(w http.ResponseWriter, r *http.Request) {
	value, failure := readImportValue(w, r)
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	result, failure := p.importCredentials(r.Context(), value)
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// saveAndEnable imports/replaces the account and enables the realm as one pool
// transaction. Pool.AddWithCommit holds authOpsMu and verifies the canonical
// file's embedded UID before writing; if enabling the realm fails, it restores
// the previous auth file/account or removes the new one. After commit the
// shared settings are projected again so a freshly imported account sees the
// current proxy slots, limits, and concurrency values.
func (p *Provider) saveAndEnable(auth Auth) (*Account, error) {
	account, err := p.pool.AddWithCommit(auth, func(committed *Account) error {
		cfg, err := SaveConfig(p.store, map[string]any{"enabled": true})
		if err != nil {
			return err
		}
		p.pool.SetConfig(cfg)
		return nil
	})
	if err != nil {
		return nil, err
	}
	_, _ = p.applySettings()
	return account, nil
}

func (p *Provider) handleAccountAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		payload, failure := readAdminPayload(w, r)
		if failure != nil {
			writeAdminError(w, failure)
			return
		}
		uid := payloadText(payload["uid"])
		if uid == "" {
			writeAdminError(w, badRequest("uid required"))
			return
		}
		_, _ = p.applySettings()

		var result map[string]any
		var actionErr error
		switch action {
		case "enable":
			actionErr = p.pool.Enable(uid)
			result = map[string]any{"ok": true, "uid": uid, "message": "已启用 " + uid}
		case "disable":
			reason := payloadText(payload["reason"])
			if reason == "" {
				reason = "manual disable"
			}
			actionErr = p.pool.Disable(uid, reason)
			result = map[string]any{"ok": true, "uid": uid, "message": "已停用 " + uid}
		case "clear-cooldown":
			actionErr = p.pool.ClearCooldown(uid)
			result = map[string]any{"ok": true, "uid": uid, "message": "已清冷却 " + uid}
		case "note":
			actionErr = p.pool.SetNote(uid, payloadText(payload["note"]))
			if actionErr == nil {
				if account := p.pool.Get(uid); account != nil {
					result = map[string]any{"ok": true, "uid": uid, "note": account.View().Note}
				}
			}
		case "tasks":
			enabled := true
			if value, ok := payload["enabled"]; ok {
				enabled = pointsTruthy(value)
			}
			actionErr = p.pool.SetTasksEnabled(uid, enabled)
			if actionErr == nil {
				if account := p.pool.Get(uid); account != nil {
					result = map[string]any{
						"ok": true, "uid": uid,
						"tasks_enabled": account.View().TasksEnabled,
					}
				}
			}
		case "proxy":
			actionErr = p.pool.SetProxySlot(uid, payloadText(payload["slot_id"]))
			if actionErr == nil {
				if account := p.pool.Get(uid); account != nil {
					view := account.View()
					result = map[string]any{
						"ok": true, "uid": view.UID,
						"proxy_slot": view.ProxySlot,
						"proxy":      view.Proxy,
						"message":    "出口已更新",
					}
				}
			}
		case "test":
			result, failure = p.testAccount(r.Context(), uid)
			if failure != nil {
				writeAdminError(w, failure)
				return
			}
		case "grant-desktop":
			result, failure = p.grantLoginPoints(r.Context(), uid, false)
			if failure != nil {
				writeAdminError(w, failure)
				return
			}
		case "grant-mobile":
			result, failure = p.grantLoginPoints(r.Context(), uid, true)
			if failure != nil {
				writeAdminError(w, failure)
				return
			}
		case "daily-active":
			summary, dailyErr := p.pool.DailyActive(r.Context(), uid, pointsTruthy(payload["force"]))
			if dailyErr != nil {
				actionErr = dailyErr
				break
			}
			writeJSON(w, http.StatusOK, summary)
			return
		case "delete":
			if p.pool.Get(uid) == nil {
				writeAdminError(w, &adminError{
					Status: http.StatusNotFound, Type: "invalid_request_error",
					Message: "account not found",
				})
				return
			}
			if err := p.pool.Remove(uid); err != nil {
				if errors.Is(err, ErrAccountNotFound) || errors.Is(err, ErrAccountDeleted) {
					writeAdminError(w, &adminError{
						Status: http.StatusNotFound, Type: "invalid_request_error",
						Message: "account not found",
					})
					return
				}
				log.Printf("raccoon: remove auth files for %s: %v", uid, err)
				writeAdminError(w, &adminError{
					Status: http.StatusInternalServerError, Type: "server_error",
					Message: "账号文件删除失败，账号仍保留；请检查账号文件权限",
				})
				return
			}
			result = map[string]any{
				"ok": true, "deleted": true, "message": "已删除 " + uid,
			}
		}
		if actionErr != nil {
			writeAdminError(w, accountActionError(actionErr))
			return
		}
		if result == nil {
			result = map[string]any{"ok": true, "uid": uid}
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func (p *Provider) handleBindDevice(w http.ResponseWriter, r *http.Request) {
	payload, failure := readAdminPayload(w, r)
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	uid := payloadText(payload["uid"])
	if uid == "" {
		writeAdminError(w, badRequest("uid required"))
		return
	}
	result, failure := p.bindDevice(r.Context(), uid)
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (p *Provider) bindDevice(ctx context.Context, uid string) (map[string]any, *adminError) {
	account := p.pool.Get(uid)
	if account == nil {
		return nil, &adminError{
			Status: http.StatusNotFound, Type: "invalid_request_error", Message: "account not found",
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if manager := p.pool.TokenManager(); manager != nil {
		if err := manager.Ensure(ctx, account); err != nil {
			failure := adminErrorFrom(err)
			if IsAuthError(err) {
				failure.Status = http.StatusUnauthorized
			}
			return nil, failure
		}
	}
	boundID, err := p.bindTrustedDevice(ctx, account)
	if err != nil {
		failure := adminErrorFrom(err)
		if IsAuthError(err) {
			failure.Status = http.StatusUnauthorized
		}
		return nil, failure
	}
	view := account.View()
	message := "可信设备绑定成功"
	if boundID == "" {
		message = "该会话已绑定可信设备"
	}
	return map[string]any{
		"ok":           true,
		"uid":          view.UID,
		"device_id":    boundID,
		"device_bound": "bound",
		"message":      message,
	}, nil
}

// bindTrustedDevice binds this gateway as a desktop device. Upstream 100002
// means the session already owns a trusted device; that is success, not an
// error, and is recorded locally so the panel stops prompting.
func (p *Provider) bindTrustedDevice(ctx context.Context, account *Account) (string, error) {
	if account == nil {
		return "", ErrAccountNotFound
	}
	account.mu.Lock()
	token := cleanToken(account.Auth.AccessToken)
	uid := strings.TrimSpace(account.Auth.UID)
	if uid == "" {
		uid = strings.TrimSpace(account.State.UID)
	}
	deviceID := strings.TrimSpace(account.Auth.ClientDeviceID)
	account.mu.Unlock()

	if token == "" {
		return "", &APIError{Kind: KindAuth, Message: "account has no access_token"}
	}
	if deviceID == "" {
		deviceID = newClientDeviceID()
	}
	client := p.currentHTTPClient()
	if client == nil {
		return "", errors.New("raccoon: http client is not configured")
	}

	headers := http.Header{"Accept": {"application/json"}}
	headers.Set("Content-Type", "application/json")
	headers.Set("Authorization", "Bearer "+token)
	headers.Set("x-client-name", "@raccoon/office-desktop")
	headers.Set("x-client-channel", "official")
	headers.Set("X-Client-Platform", "desktop-windows")
	headers.Set("X-Client-Device-ID", deviceID)
	headers.Set("X-Client-Version", "v1.1.0")

	body, err := json.Marshal(map[string]any{
		"client_device_id_source": "unknown",
		"client_device_id":        deviceID,
		"client_platform":         "desktop-windows",
		"client_version":          "v1.1.0",
		"device_name":             deviceNameForUID(uid),
		"os":                      "windows",
		"os_version":              "10.0.19045",
		"application":             "desktop",
		"push_permission":         "unknown",
	})
	if err != nil {
		return "", errors.New("raccoon: cannot build device bind request")
	}
	payload, err := client.DoJSON(
		ctx, http.MethodPost, DeviceBindPath, headers, body, account.ProxyURL(), token,
	)
	if err != nil {
		if deviceAlreadyBound(err) {
			_ = account.markDeviceBound(deviceID, formatWireTime(p.nowTime()))
			return "", nil
		}
		return "", err
	}
	boundID := ""
	if data, ok := payload["data"].(map[string]any); ok {
		boundID = strings.TrimSpace(pointsText(data["device_id"]))
	}
	if boundID == "" {
		boundID = strings.TrimSpace(pointsText(payload["device_id"]))
	}
	if err := account.markDeviceBound(deviceID, formatWireTime(p.nowTime())); err != nil {
		return "", err
	}
	return boundID, nil
}

func deviceAlreadyBound(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr == nil {
		return false
	}
	if strings.TrimSpace(apiErr.Code) == "100002" {
		return true
	}
	return strings.Contains(strings.ToLower(apiErr.Message), "100002")
}

func newClientDeviceID() string {
	raw, err := randomHex(16)
	if err != nil || len(raw) < 32 {
		return "desktop-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	return raw[0:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:20] + "-" + raw[20:32]
}

func deviceNameForUID(uid string) string {
	sum := sha256.Sum256([]byte("device-name|" + uid))
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ0123456789"
	out := make([]byte, 7)
	for index := range out {
		out[index] = alphabet[int(sum[index])%len(alphabet)]
	}
	return "DESKTOP-" + string(out)
}

func (p *Provider) testAccount(ctx context.Context, uid string) (map[string]any, *adminError) {
	account := p.pool.Get(uid)
	if account == nil {
		return nil, &adminError{
			Status: http.StatusNotFound, Type: "invalid_request_error", Message: "account not found",
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := p.fetchAccountCatalog(ctx, account); err != nil {
		currentUID, _ := account.currentUID()
		return map[string]any{
			"ok":      false,
			"uid":     currentUID,
			"message": redactedPointsError(err, account, maxPointsErrorRunes),
		}, nil
	}
	creditsCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	credits, _ := p.pool.FetchCredits(creditsCtx, account, true)
	cancel()
	view := account.View()
	seconds := int64(account.TokenRemaining(p.nowTime()) / time.Second)
	return map[string]any{
		"ok":              true,
		"uid":             view.UID,
		"models":          view.Models,
		"credits":         credits,
		"token_remaining": formatTokenRemaining(seconds),
		"token_seconds":   seconds,
		"message":         "连接正常",
	}, nil
}

func (p *Provider) fetchAccountCatalog(ctx context.Context, account *Account) ([]providers.Model, error) {
	client := p.pool.HTTPClient()
	if client == nil {
		return nil, errors.New("raccoon: catalog http client is not configured")
	}
	tokens := p.pool.TokenManager()
	return p.pool.fetchAccountCatalog(ctx, account, client, tokens)
}

func (p *Provider) grantLoginPoints(ctx context.Context, uid string, mobile bool) (map[string]any, *adminError) {
	account := p.pool.Get(uid)
	if account == nil {
		return nil, &adminError{
			Status: http.StatusNotFound, Type: "invalid_request_error", Message: "account not found",
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var granted *GrantResult
	var err error
	rewardName := "桌面端登录奖励"
	if mobile {
		rewardName = "移动端登录奖励"
		granted, err = p.pool.GrantMobileReward(ctx, account)
	} else {
		granted, err = p.pool.GrantDesktopReward(ctx, account)
	}
	if err != nil {
		failure := adminErrorFrom(err)
		failure.Message = redactedPointsError(err, account, maxPointsErrorRunes)
		return nil, failure
	}

	var credits *CreditsSnapshot
	var tasks *PointsTasks
	warnings := make([]string, 0, 2)
	creditsCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	credits, creditsErr := p.pool.FetchCredits(creditsCtx, account, true)
	cancel()
	if creditsErr != nil {
		warnings = append(warnings,
			redactedPointsError(creditsErr, account, maxPointsErrorRunes))
	}
	tasksCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	tasks, tasksErr := p.pool.FetchTasks(tasksCtx, account, true)
	cancel()
	if tasksErr != nil {
		warnings = append(warnings,
			redactedPointsError(tasksErr, account, maxPointsErrorRunes))
	}

	var message string
	if granted.Granted {
		message = fmt.Sprintf("已领取 %d %s", granted.Points, rewardName)
	} else {
		message = rewardName + "已领取过"
	}
	if len(warnings) > 0 {
		message += "；部分数据刷新失败：" + strings.Join(warnings, "；")
	}
	currentUID, _ := account.currentUID()
	return map[string]any{
		"ok":      true,
		"uid":     currentUID,
		"granted": granted.Granted,
		"points":  granted.Points,
		"message": message,
		"credits": credits,
		"tasks":   tasks,
	}, nil
}

func (p *Provider) handleCreditsRefresh(w http.ResponseWriter, r *http.Request) {
	payload, failure := readAdminPayload(w, r)
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	_, _ = p.applySettings()
	results, err := p.pool.RefreshCredits(r.Context(), payloadText(payload["uid"]))
	if err != nil {
		writeAdminError(w, adminErrorFrom(err))
		return
	}
	ok := true
	for _, row := range results {
		if !row.OK {
			ok = false
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       ok,
		"accounts": results,
		"message":  fmt.Sprintf("已刷新 %d 个账号的积分", len(results)),
	})
}

func (p *Provider) handleKeepalive(w http.ResponseWriter, r *http.Request) {
	if _, failure := readAdminPayload(w, r); failure != nil {
		writeAdminError(w, failure)
		return
	}
	_, _ = p.applySettings()
	result, err := p.keepalive(r.Context())
	if err != nil {
		writeAdminError(w, adminErrorFrom(err))
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (p *Provider) keepalive(ctx context.Context) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	allAccounts := p.pool.Accounts()
	accounts := append([]*Account(nil), allAccounts...)
	pacer := p.pool.newCheckinPacer()
	pacer.Shuffle(len(accounts), func(i, j int) {
		accounts[i], accounts[j] = accounts[j], accounts[i]
	})
	now := p.nowTime()
	tokens := p.pool.TokenManager()
	refreshed := 0
	attempted := 0
	errorList := make([]string, 0)

	for _, account := range accounts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		account.mu.Lock()
		disabled := account.State.Disabled || account.State.ManualDisabled
		account.mu.Unlock()
		if disabled {
			continue
		}
		if !account.refreshDue(now) && !account.tokenIsExpired(now) {
			continue
		}
		nickname := account.View().Nickname
		if tokens == nil {
			errorList = append(errorList, nickname+": raccoon: token manager is not configured")
			continue
		}
		if attempted > 0 {
			if err := pacer.Pause(ctx, p.pool.checkinDelayRange()); err != nil {
				return nil, err
			}
		}
		attempted++
		generation := account.credentialGeneration()
		if err := tokens.Ensure(ctx, account); err != nil {
			errorList = append(errorList,
				nickname+": "+redactedPointsError(err, account, 160))
			continue
		}
		if account.credentialGeneration() != generation {
			refreshed++
		}
	}

	var target *Account
	for _, account := range allAccounts {
		account.mu.Lock()
		disabled := account.State.Disabled || account.State.ManualDisabled
		account.mu.Unlock()
		if !disabled && account.Healthy(now) {
			target = account
			break
		}
	}
	if target == nil {
		for _, account := range allAccounts {
			account.mu.Lock()
			disabled := account.State.Disabled || account.State.ManualDisabled
			account.mu.Unlock()
			if !disabled {
				target = account
				break
			}
		}
	}

	models := len(seedCatalogModels())
	catalog := map[string]any{"source": "seed", "models": models}
	if target != nil {
		catalogCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, err := p.fetchAccountCatalog(catalogCtx, target)
		cancel()
		view := target.View()
		if err != nil {
			errorList = append(errorList,
				"catalog: "+redactedPointsError(err, target, 160))
			if view.Models > 0 {
				models = view.Models
				catalog = map[string]any{"source": "raccoon", "models": models}
			}
		} else {
			models = view.Models
			catalog = map[string]any{"source": "raccoon", "models": models}
		}
	}

	ok := len(errorList) == 0
	if len(errorList) > 3 {
		errorList = errorList[:3]
	}
	return map[string]any{
		"ok":        ok,
		"accounts":  len(allAccounts),
		"refreshed": refreshed,
		"models":    models,
		"catalog":   catalog,
		"errors":    errorList,
		"message": fmt.Sprintf(
			"已检查 %d 个账号，续期 %d 个，模型 %d 个",
			len(allAccounts), refreshed, models,
		),
	}, nil
}

func (p *Provider) handleModelsRefresh(w http.ResponseWriter, r *http.Request) {
	if _, failure := readAdminPayload(w, r); failure != nil {
		writeAdminError(w, failure)
		return
	}
	writeJSON(w, http.StatusOK, p.refreshModels(r.Context()))
}

func (p *Provider) handleConnectionTest(w http.ResponseWriter, r *http.Request) {
	if _, failure := readAdminPayload(w, r); failure != nil {
		writeAdminError(w, failure)
		return
	}
	cfg, err := p.applySettings()
	if err != nil {
		writeAdminError(w, adminErrorFrom(err))
		return
	}
	if !cfg.Enabled {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             false,
			"models":         0,
			"catalog_source": "",
			"message":        "小浣熊出口未启用：请先在设置页启用，或导入 auth.json。",
		})
		return
	}
	data := p.refreshModels(r.Context())
	ok, _ := data["ok"].(bool)
	if !ok {
		message, _ := data["message"].(string)
		if strings.TrimSpace(message) == "" {
			message = "上游模型目录不可用"
		}
		writeAdminError(w, &adminError{
			Status: http.StatusBadGateway, Type: "invalid_request_error", Message: message,
		})
		return
	}
	catalog, _ := data["catalog"].(map[string]any)
	source, _ := catalog["source"].(string)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"models":         data["models"],
		"catalog_source": source,
		"message":        "连接正常",
	})
}

func (p *Provider) handleOAuthPoll(w http.ResponseWriter, r *http.Request) {
	payload, failure := readAdminPayload(w, r)
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	result, failure := p.oauthPoll(payloadText(payload["session_id"]))
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (p *Provider) handleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	payload, failure := readAdminPayload(w, r)
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	result, failure := p.oauthCallback(
		r.Context(),
		payloadText(payload["session_id"]),
		payloadText(payload["callback_url"]),
		payloadText(payload["code"]),
		payloadText(payload["state"]),
	)
	if failure != nil {
		writeAdminError(w, failure)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (p *Provider) handleCallbackGET(w http.ResponseWriter, r *http.Request) {
	status, body := p.oauthCallbackGET(r.Context(), r.URL.Query())
	raw := []byte(body)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Connection", "close")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
