package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/transport"
)

const (
	trialNotActivatedCode = "14017"
	trialActivationCD     = 10 * time.Minute
	intlRegisterWebUA     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
)

var intlRegisterWhitelist = []string{"SG", "HK", "MO", "MY", "TH", "PH", "ID"}

type IntlTrialActivation struct {
	OK           bool   `json:"ok"`
	Activated    bool   `json:"activated"`
	Country      string `json:"country,omitempty"`
	TrialClaimed bool   `json:"trial_claimed,omitempty"`
	TrialAlready bool   `json:"trial_already,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// activateIntlTrial handles upstream HTTP 429 / code 14017 for an intl account
// by completing the overseas registration region and claiming the one-time
// trial package. It is called only after the account actually hits 14017 and is
// throttled to one attempt per account per 10 minutes.
func (p *Provider) activateIntlTrial(ctx context.Context, account *Account, force bool) (IntlTrialActivation, error) {
	result := IntlTrialActivation{}
	if p == nil || account == nil {
		result.Reason = "missing_account"
		return result, errors.New("workbuddy: trial activation requires an account")
	}
	account.mu.RLock()
	auth := account.Auth
	account.mu.RUnlock()
	uid := strings.TrimSpace(auth.UID)
	token := strings.TrimSpace(auth.AccessToken)
	if auth.Realm != realmIntl {
		result.Reason = "not_intl"
		return result, nil
	}
	if uid == "" || token == "" {
		result.Reason = "missing_credentials"
		return result, nil
	}
	now := time.Now()
	ctx = transport.WithAccountUID(ctx, uid)
	p.trialActivationMu.Lock()
	if p.trialActivationAt == nil {
		p.trialActivationAt = map[string]time.Time{}
	}
	if !force {
		if last := p.trialActivationAt[uid]; !last.IsZero() && now.Sub(last) < trialActivationCD {
			p.trialActivationMu.Unlock()
			result.Reason = "cooldown"
			return result, nil
		}
	}
	p.trialActivationAt[uid] = now
	p.trialActivationMu.Unlock()

	if p.transport == nil {
		result.Reason = "transport_unavailable"
		return result, errors.New("workbuddy: trial activation transport is unavailable")
	}
	base := strings.TrimRight(strings.TrimSpace(p.trialBaseURL), "/")
	if base == "" {
		base = "https://www.workbuddy.ai"
	}
	proxy := account.ProxyURL()
	regPath := "/auth/realms/copilot/overseas/user/register?userId=" + url.QueryEscape(uid)
	uidHeader := map[string]string{"X-User-Id": uid}

	status, body, err := p.intlRegisterJSON(ctx, base, regPath, token, http.MethodGet, nil, uidHeader, proxy)
	if err != nil {
		result.Reason = "register_check_error: " + err.Error()
		return result, nil
	}
	code := creditNumber(body["code"])
	msg := strings.ToLower(creditText(body["msg"]))
	countryUsed := ""
	if code != 200 {
		needsRegion := code == 500 || strings.Contains(msg, "region required")
		if !needsRegion {
			result.Reason = "register_failed"
			return result, nil
		}
		chosen := map[string]string{"Code": "65", "EnName": "Singapore", "IOS2": "SG"}
		status, body, err = p.intlRegisterJSON(ctx, base, "/billing/area/get-country-code", token, http.MethodPost,
			map[string]any{"filterForbidden": 1}, nil, proxy)
		if err == nil && status == http.StatusOK && creditNumber(body["code"]) == 0 {
			inner := body["data"]
			if text, ok := inner.(string); ok {
				var decoded any
				if json.Unmarshal([]byte(text), &decoded) == nil {
					inner = decoded
				}
			}
			if data, ok := inner.(map[string]any); ok {
				if nested, ok := data["data"].(map[string]any); ok {
					data = nested
				}
				if list, ok := data["list"].([]any); ok {
					byISO := map[string]map[string]any{}
					for _, raw := range list {
						item, _ := raw.(map[string]any)
						if item == nil {
							continue
						}
						byISO[strings.ToUpper(strings.TrimSpace(creditText(item["IOS2"])))] = item
					}
					preferred := strings.ToUpper(strings.TrimSpace(os.Getenv("WB_INTL_ACTIVATE_REGION")))
					order := []string{}
					if preferred != "" {
						order = append(order, preferred)
					}
					for _, iso := range intlRegisterWhitelist {
						if iso != preferred {
							order = append(order, iso)
						}
					}
					for _, iso := range order {
						item := byISO[iso]
						if item == nil {
							continue
						}
						cCode := strings.TrimSpace(creditText(item["Code"]))
						enName := strings.TrimSpace(creditText(item["EnName"]))
						if cCode != "" && enName != "" {
							chosen = map[string]string{"Code": cCode, "EnName": enName, "IOS2": iso}
							break
						}
					}
				}
			}
		}
		submitBody := map[string]any{"attributes": map[string]any{
			"countryCode":     []string{chosen["Code"]},
			"countryFullName": []string{chosen["EnName"]},
			"countryName":     []string{chosen["IOS2"]},
		}}
		status, body, err = p.intlRegisterJSON(ctx, base, "/console/login/account", token, http.MethodPost, submitBody, nil, proxy)
		if err != nil {
			result.Reason = "submit_region_error: " + err.Error()
			return result, nil
		}
		if status != http.StatusOK || (body["code"] != nil && creditNumber(body["code"]) != 0) {
			result.Reason = "submit_region_failed"
			return result, nil
		}
		countryUsed = chosen["IOS2"]
		status, body, err = p.intlRegisterJSON(ctx, base, regPath, token, http.MethodGet, nil, uidHeader, proxy)
		if err != nil {
			result.Reason = "register_retry_error: " + err.Error()
			return result, nil
		}
		if creditNumber(body["code"]) != 200 {
			result.Reason = "register_still_failed"
			return result, nil
		}
	}
	// Activation succeeded; best-effort one-time trial package claim. 14051
	// means it was already claimed and is treated as success.
	status, body, err = p.intlRegisterJSON(ctx, base, "/billing/ide/trial", token, http.MethodPost, map[string]any{},
		map[string]string{"X-User-Id": uid, "X-Domain": "www.workbuddy.ai"}, proxy)
	if err == nil && status == http.StatusOK {
		switch creditNumber(body["code"]) {
		case 0:
			result.TrialClaimed = true
		case 14051:
			result.TrialAlready = true
		}
	}
	result.OK = true
	result.Activated = true
	result.Country = countryUsed
	return result, nil
}

func (p *Provider) intlRegisterJSON(
	ctx context.Context,
	base, path, token, method string,
	payload any,
	extraHeaders map[string]string,
	proxy string,
) (int, map[string]any, error) {
	var bodyBytes []byte
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		bodyBytes = encoded
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(reqCtx, method, base+path, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, nil, errors.New("invalid trial activation request")
	}
	request.Header.Set("User-Agent", intlRegisterWebUA)
	request.Header.Set("Accept", "application/json, text/plain, */*")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", base)
	request.Header.Set("Referer", base+"/")
	request.Header.Set("Authorization", "Bearer "+token)
	for key, value := range extraHeaders {
		request.Header.Set(key, value)
	}
	response, err := p.transport.Do(reqCtx, request, proxy)
	if err != nil {
		if uid := transport.AccountUID(reqCtx); uid != "" && p.transport != nil {
			p.transport.DropAccountIdle(uid)
		}
		return 0, nil, errors.New("trial activation request failed")
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return response.StatusCode, nil, errors.New("trial activation response read failed")
	}
	decoded := map[string]any{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil || decoded == nil {
		decoded = map[string]any{}
	}
	return response.StatusCode, decoded, nil
}
