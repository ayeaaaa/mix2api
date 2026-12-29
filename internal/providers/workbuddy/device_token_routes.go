package workbuddy

import (
	"encoding/json"
	"net/http"
	"strings"
)

func (p *Provider) deviceTokenAccount(uid string) (*Account, string, string) {
	if p == nil || strings.TrimSpace(uid) == "" {
		return nil, "", ""
	}
	for _, provider := range p.allProviders() {
		if provider == nil {
			continue
		}
		account := provider.Pool().Get(uid)
		if account == nil {
			continue
		}
		auth := account.Auth
		return account, provider.realm, authDeviceToken(auth)
	}
	return nil, "", ""
}

func (p *Provider) deviceTokenStatusFor(uid, realm string) map[string]any {
	dir := p.accountsDir
	if strings.TrimSpace(uid) != "" {
		if _, accountRealm, accountToken := p.deviceTokenAccount(uid); accountRealm != "" {
			realm = accountRealm
			return DeviceTokenStatus(dir, realm, uid, accountToken)
		}
	}
	return DeviceTokenStatus(dir, realm, uid, "")
}

func (p *Provider) handleDeviceTokenGet(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.URL.Query().Get("uid"))
	realm := strings.TrimSpace(r.URL.Query().Get("realm"))
	writeWBAdminJSON(w, http.StatusOK, p.deviceTokenStatusFor(uid, realm))
}

func (p *Provider) handleDeviceTokenPut(w http.ResponseWriter, r *http.Request) {
	payload, failure := readWBAdminPayload(w, r)
	if failure != nil {
		writeWBAdminError(w, failure)
		return
	}
	token, _ := payload["token"].(string)
	uid, _ := payload["uid"].(string)
	ttl := 0
	if raw, exists := payload["ttl_seconds"]; exists && raw != nil {
		value, ok := wbAdminInt(raw)
		if !ok {
			writeWBAdminError(w, wbBadRequest("ttl_seconds must be an integer"))
			return
		}
		ttl = value
	}
	if err := SetPushedDeviceToken(p.accountsDir, token, uid, ttl); err != nil {
		writeWBAdminError(w, wbBadRequest(err.Error()))
		return
	}
	writeWBAdminJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"device_token_status": p.deviceTokenStatusFor(strings.TrimSpace(uid), ""),
	})
}

func (p *Provider) handleDeviceTokenDelete(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.URL.Query().Get("uid"))
	clearAll := r.URL.Query().Get("all") == "1" || strings.EqualFold(r.URL.Query().Get("all"), "true")
	if r.Body != nil {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err == nil && payload != nil {
			if value, _ := payload["uid"].(string); strings.TrimSpace(value) != "" {
				uid = strings.TrimSpace(value)
			}
			if value, ok := payload["clear_all"].(bool); ok {
				clearAll = value
			}
		}
	}
	if err := ClearPushedDeviceToken(p.accountsDir, uid, clearAll); err != nil {
		writeWBAdminError(w, wbServerError("device token clear failed"))
		return
	}
	writeWBAdminJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"device_token_status": p.deviceTokenStatusFor("", ""),
	})
}

func (p *Provider) handleDeviceTokenReload(w http.ResponseWriter, r *http.Request) {
	ResetDeviceTokenCache()
	writeWBAdminJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"device_token_status": p.deviceTokenStatusFor("", ""),
	})
}
