package raccoon

import (
	"strings"
	"time"
)

const (
	// Upstream v2.9.4 risk-control cooldowns. 200108/200109 are account-level
	// risk verdicts: retrying during the window can extend the ban.
	riskControlCooldown200108 = 12 * time.Hour
	riskControlCooldown200109 = 4 * time.Hour

	// creditCooldown mirrors upstream's CREDIT_COOLDOWN for Raccoon quota
	// exhaustion (14018/1000007/credits exhausted).
	creditCooldown = 12 * time.Hour
)

// HourlyLimitError reports that every eligible account reached its rolling
// one-hour successful-call budget. It carries the earliest window recovery.
type HourlyLimitError struct {
	RetryAfter time.Duration
}

func (e *HourlyLimitError) Error() string {
	if e == nil {
		return "raccoon: hourly limit reached"
	}
	return "raccoon: hourly limit reached"
}

// riskControlCode extracts upstream's account-level risk verdict from an error
// message or business code. Only the two official business codes and the three
// official Chinese phrases are recognized.
func riskControlCode(text string) string {
	raw := strings.TrimSpace(text)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "200108") {
		return "200108"
	}
	if strings.Contains(raw, "200109") {
		return "200109"
	}
	for _, phrase := range []string{"存在异常调用", "检测到异常调用", "非官方客户端"} {
		if strings.Contains(raw, phrase) {
			return "200109"
		}
	}
	return ""
}

func riskControlCooldown(code string) time.Duration {
	switch strings.TrimSpace(code) {
	case "200108":
		return riskControlCooldown200108
	case "200109":
		return riskControlCooldown200109
	default:
		return 0
	}
}

// quotaSignal mirrors upstream _quota_signal: a business-level quota/credit
// exhaustion is distinct from an ordinary 429 and should park the account for
// the credit cooldown window.
func quotaSignal(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"14018", "1000007", "credits exhausted", "credit exhausted",
		"point_exhausted", "credit_exhausted", "credits_exhausted",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if strings.Contains(lower, "insufficient") {
		for _, word := range []string{"point", "credit", "balance", "quota", "余额", "积分", "额度"} {
			if strings.Contains(lower, word) {
				return true
			}
		}
	}
	for _, pair := range [][2]string{
		{"积分", "不足"}, {"积分", "耗尽"}, {"额度", "不足"}, {"额度", "耗尽"},
		{"余额", "不足"}, {"余额", "耗尽"},
	} {
		if strings.Contains(lower, pair[0]) && strings.Contains(lower, pair[1]) {
			return true
		}
	}
	if strings.Contains(lower, "quota") &&
		(strings.Contains(lower, "exceeded") || strings.Contains(lower, "exhausted")) {
		return true
	}
	return false
}

// contentFilterSignal mirrors upstream's explicit content-moderation business
// codes. These reject the request itself and must not penalize the account.
func contentFilterSignal(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"common_sensitive_words", "sensitive_words_error",
		"content has sensitive words", "new_sensitive", "100041",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if strings.Contains(lower, "1026") {
		for _, word := range []string{"sensitive", "audit", "审核", "敏感", "内容"} {
			if strings.Contains(lower, word) {
				return true
			}
		}
	}
	return false
}

func sessionDeadSignal(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"unauthorized", "invalid token", "token expired", "token is expired",
		"token_expired", "authorization_verify_error", "invalid_grant",
		"200009", "登录态已失效", "凭证已失效", "请重新登录",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func limiterSignal(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"limiter_request_error", "request exceed max time", "200103", "200109",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func classifyHTTPError(status int, bodyText, message, code string) ErrorKind {
	combined := strings.TrimSpace(code + " " + bodyText + " " + message)
	risk := riskControlCode(combined)
	if risk != "" && (status == 0 || status == 403 || status == 429) {
		return KindRateLimited
	}
	if status >= 400 && contentFilterSignal(combined) {
		return KindBadRequest
	}
	if code == "200009" || status == 401 || status == 403 {
		return KindAuth
	}
	if status == 402 || ((status == 400 || status == 429) && quotaSignal(combined)) {
		return KindCreditExhausted
	}
	if status == 429 || (status == 400 && limiterSignal(combined)) {
		return KindRateLimited
	}
	switch {
	case status == 400:
		return KindBadRequest
	case status == 404:
		return KindNotFound
	case status >= 500:
		return KindUpstream
	default:
		return KindTransient
	}
}

func classifyEmbeddedError(status int, message, code string) *APIError {
	combined := strings.TrimSpace(code + " " + message)
	risk := riskControlCode(combined)
	if risk != "" {
		return &APIError{Kind: KindRateLimited, Status: 429, Message: message, Code: risk}
	}
	if contentFilterSignal(combined) {
		return &APIError{Kind: KindBadRequest, Status: 400, Message: message, Code: code}
	}
	if quotaSignal(combined) {
		return &APIError{Kind: KindCreditExhausted, Status: 429, Message: message, Code: code}
	}
	if limiterSignal(combined) {
		return &APIError{Kind: KindRateLimited, Status: 429, Message: message, Code: code}
	}
	if sessionDeadSignal(combined) {
		return &APIError{Kind: KindAuth, Status: 401, Message: message, Code: code}
	}
	normalized := strings.ToLower(strings.TrimSpace(code))
	switch {
	case status == 401 || status == 403:
		return &APIError{Kind: KindAuth, Status: status, Message: message, Code: code}
	case status == 400 || embeddedBadRequestCode(normalized):
		return &APIError{Kind: KindBadRequest, Status: 400, Message: message, Code: code}
	case status == 429 || normalized == "429":
		return &APIError{Kind: KindRateLimited, Status: 429, Message: message, Code: code}
	default:
		return &APIError{Kind: KindUpstream, Status: status, Message: message, Code: code}
	}
}
