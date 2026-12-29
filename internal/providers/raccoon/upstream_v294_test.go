package raccoon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func TestRaccoonRiskControlCooldown(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	cases := []struct {
		name     string
		message  string
		wantCode string
		want     time.Duration
	}{
		{"200108 twelve hours", "HTTP 403: code=200108 risk", "200108", 12 * time.Hour},
		{"200109 four hours", "HTTP 429: 200109", "200109", 4 * time.Hour},
		{"chinese abnormal call", "检测到异常调用", "200109", 4 * time.Hour},
		{"non official client", "非官方客户端", "200109", 4 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fixedPool(t, now, Config{MaxConcurrent: 1}, "a")
			p.rateJitterFloat64 = func() float64 { return 0.5 }
			a := p.Get("a")
			if got := riskControlCode(tc.message); got != tc.wantCode {
				t.Fatalf("riskControlCode(%q) = %q, want %q", tc.message, got, tc.wantCode)
			}
			if err := p.NoteRateLimit(a, tc.message, "model-1"); err != nil {
				t.Fatal(err)
			}
			a.mu.Lock()
			until := a.State.CoolUntil
			modelCooling := a.modelCoolingLocked("model-1", now)
			recent429 := a.recent429CountLocked(now)
			rateCount := a.rateErrCount
			a.mu.Unlock()
			if got := until.Sub(now); got != tc.want {
				t.Fatalf("risk cooldown = %v, want %v", got, tc.want)
			}
			if modelCooling {
				t.Fatal("risk cooldown must be account-wide, not model-only")
			}
			if recent429 != 0 {
				t.Fatalf("risk cooldown recorded recent429 = %d, want 0", recent429)
			}
			if rateCount != 1 {
				t.Fatalf("rateErrCount = %d, want 1", rateCount)
			}
		})
	}
}

func TestRaccoonErrorBusinessClassification(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantKind   ErrorKind
		wantCode   string
		wantStatus int
	}{
		{
			name:       "403 risk 200108",
			status:     http.StatusForbidden,
			body:       `{"code":"200108","message":"risk control"}`,
			wantKind:   KindRateLimited,
			wantCode:   "200108",
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "429 risk 200109",
			status:     http.StatusTooManyRequests,
			body:       `{"code":"200109","message":"检测到异常调用"}`,
			wantKind:   KindRateLimited,
			wantCode:   "200109",
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "200009 session dead",
			status:     http.StatusForbidden,
			body:       `{"code":"200009","message":"登录态已失效"}`,
			wantKind:   KindAuth,
			wantCode:   "200009",
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "1000007 quota exhausted",
			status:     http.StatusBadRequest,
			body:       `{"code":"1000007","message":"余额不足"}`,
			wantKind:   KindCreditExhausted,
			wantCode:   "1000007",
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "14018 quota exhausted",
			status:     http.StatusTooManyRequests,
			body:       `{"code":"14018","message":"quota exceeded"}`,
			wantKind:   KindCreditExhausted,
			wantCode:   "14018",
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "content filter is bad request",
			status:     http.StatusBadRequest,
			body:       `{"code":"100041","message":"content has sensitive words"}`,
			wantKind:   KindBadRequest,
			wantCode:   "100041",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "nested error code risk",
			status:     http.StatusForbidden,
			body:       `{"error":{"code":"200109","message":"risk"}}`,
			wantKind:   KindRateLimited,
			wantCode:   "200109",
			wantStatus: http.StatusTooManyRequests,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := newAPIError(tc.status, []byte(tc.body))
			if got.Kind != tc.wantKind {
				t.Fatalf("Kind = %v, want %v", got.Kind, tc.wantKind)
			}
			if got.Code != tc.wantCode {
				t.Fatalf("Code = %q, want %q", got.Code, tc.wantCode)
			}
			if got.HTTPStatus() != tc.wantStatus {
				t.Fatalf("HTTPStatus = %d, want %d", got.HTTPStatus(), tc.wantStatus)
			}
		})
	}
}

func TestRaccoonRiskErrorFailsOverAndCoolsAccount(t *testing.T) {
	p, tokens := newChatPool(t, Config{Enabled: true, MaxConcurrent: 1}, "u-risk-a", "u-risk-b")
	fake := &chatFake{
		statusByToken: map[string]int{tokens["u-risk-a"]: http.StatusForbidden},
		errorMessage:  "risk control",
		errorCode:     "200108",
	}
	server := httptest.NewServer(fake)
	defer server.Close()
	configureChatPool(t, p, server.URL)

	stream, err := p.OpenChat(context.Background(), chatRequest(chatRaw(t, map[string]any{
		"model":    "raccoon-090dd3",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}), ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	drainChat(t, stream)
	_ = stream.Close()

	first := p.Get("u-risk-a")
	first.mu.Lock()
	coolUntil := first.State.CoolUntil
	modelCooling := first.modelCoolingLocked("raccoon-090dd3", time.Now())
	first.mu.Unlock()
	if remaining := time.Until(coolUntil); remaining < 11*time.Hour+59*time.Minute {
		t.Fatalf("risk account cooldown remaining = %v, want ~12h", remaining)
	}
	if modelCooling {
		t.Fatal("risk 200108 must cool the whole account, not just the model")
	}
	if accountDisabled(first) {
		t.Fatal("risk 200108 must cool, not permanently disable, the account")
	}
}

func TestRaccoonHourlyLimitConfig(t *testing.T) {
	t.Setenv("WB_RACCOON_HOURLY_LIMIT", "")
	store := config.New(filepath.Join(t.TempDir(), "settings.json"))
	if got := LoadConfig(store).HourlyLimit; got != 0 {
		t.Fatalf("default hourly_limit = %d, want 0", got)
	}
	got, err := SaveConfig(store, map[string]any{"hourly_limit": 25})
	if err != nil {
		t.Fatal(err)
	}
	if got.HourlyLimit != 25 {
		t.Fatalf("saved hourly_limit = %d, want 25", got.HourlyLimit)
	}
	got, err = SaveConfig(store, map[string]any{"hourly_limit": 99})
	if err != nil {
		t.Fatal(err)
	}
	if got.HourlyLimit != 50 {
		t.Fatalf("clamped hourly_limit = %d, want 50", got.HourlyLimit)
	}
	got, err = SaveConfig(store, map[string]any{"hourly_limit": -1})
	if err != nil {
		t.Fatal(err)
	}
	if got.HourlyLimit != 0 {
		t.Fatalf("negative hourly_limit = %d, want 0", got.HourlyLimit)
	}

	t.Setenv("WB_RACCOON_HOURLY_LIMIT", "12")
	if gotLimit := LoadConfig(store).HourlyLimit; gotLimit != 12 {
		t.Fatalf("env override hourly_limit = %d, want 12", gotLimit)
	}
	t.Setenv("WB_RACCOON_HOURLY_LIMIT", "not-a-number")
	if gotLimit := LoadConfig(store).HourlyLimit; gotLimit != 0 {
		t.Fatalf("invalid env hourly_limit = %d, want stored 0", gotLimit)
	}
}

func TestRaccoonHourlyLimitPickAndRetryAfter(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	p := fixedPool(t, now, Config{MaxConcurrent: 1, HourlyLimit: 1}, "a", "b")
	a, b := p.Get("a"), p.Get("b")
	if !p.Acquire(a) {
		t.Fatal("could not acquire a")
	}
	p.Release(a)

	got, err := p.Pick("", "", nil)
	if err != nil || got != b {
		t.Fatalf("Pick with a at hourly limit = %v, %v; want b", accountUID(t, got), err)
	}
	if !p.Acquire(b) {
		t.Fatal("could not acquire b")
	}
	p.Release(b)

	if _, err := p.Pick("", "", nil); err == nil {
		t.Fatal("Pick with every account hourly-limited succeeded")
	} else {
		var hourly *HourlyLimitError
		if !errors.As(err, &hourly) {
			t.Fatalf("Pick error = %T %v, want *HourlyLimitError", err, err)
		}
		if hourly.RetryAfter <= 0 || hourly.RetryAfter > time.Hour {
			t.Fatalf("RetryAfter = %v, want (0, 1h]", hourly.RetryAfter)
		}
	}

	viewA := a.View()
	if viewA.HourlyLimit != 1 || viewA.HourlyUsed != 1 {
		t.Fatalf("view hourly fields = %d/%d, want 1/1", viewA.HourlyLimit, viewA.HourlyUsed)
	}

	p.now = func() time.Time { return now.Add(time.Hour + time.Second) }
	if got, err := p.Pick("", "", nil); err != nil {
		t.Fatalf("Pick after hourly window expired: %v", err)
	} else if got != a && got != b {
		t.Fatalf("Pick after hourly window = %v, want an account", accountUID(t, got))
	}
}

func TestRaccoonHourlyLimitOpenChatReturns429(t *testing.T) {
	p, _ := newChatPool(t, Config{Enabled: true, MaxConcurrent: 1, HourlyLimit: 1}, "u-hour")
	fake := &chatFake{}
	server := httptest.NewServer(fake)
	defer server.Close()
	configureChatPool(t, p, server.URL)

	stream, err := p.OpenChat(context.Background(), chatRequest(chatRaw(t, map[string]any{
		"model":    "raccoon-090dd3",
		"messages": []map[string]any{{"role": "user", "content": "first"}},
	}), ""))
	if err != nil {
		t.Fatalf("first OpenChat: %v", err)
	}
	drainChat(t, stream)
	_ = stream.Close()

	_, err = p.OpenChat(context.Background(), chatRequest(chatRaw(t, map[string]any{
		"model":    "raccoon-090dd3",
		"messages": []map[string]any{{"role": "user", "content": "second"}},
	}), ""))
	if err == nil {
		t.Fatal("second OpenChat succeeded despite hourly limit")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("second OpenChat error = %T %v, want *APIError", err, err)
	}
	if apiErr.Kind != KindRateLimited || apiErr.HTTPStatus() != http.StatusTooManyRequests {
		t.Fatalf("hourly limit APIError = kind %v status %d, want rate-limited 429", apiErr.Kind, apiErr.HTTPStatus())
	}
	if apiErr.RetryAfter <= 0 || apiErr.ResetAt.IsZero() {
		t.Fatalf("hourly limit retry metadata = %v/%v, want positive", apiErr.RetryAfter, apiErr.ResetAt)
	}
}

func TestRaccoonDailyPointsProbeClaimed(t *testing.T) {
	fixture := newPointsFixture(t)
	clearDailyGrantBills(fixture.fake)
	fixture.fake.update(func(f *pointsFake) {
		f.dailyPointClaim = map[string]any{"enabled": true, "status": "claimed"}
	})
	summary, err := fixture.p.DailyActive(context.Background(), fixture.uid, true)
	if err != nil {
		t.Fatalf("DailyActive: %v", err)
	}
	if !summary.OK || len(summary.Results) != 1 {
		t.Fatalf("summary = %+v, want ok with one result", summary)
	}
	result := summary.Results[0]
	if !result.OK || result.Status != "already" || result.Granted || result.Points != 0 {
		t.Fatalf("claimed probe = %+v, want ok/already without points", result)
	}
	if !strings.Contains(result.Message, "已领取") {
		t.Fatalf("claimed message = %q", result.Message)
	}
	if result.DailyClaim == nil || result.DailyClaim["status"] != "claimed" {
		t.Fatalf("daily_claim = %#v, want status claimed", result.DailyClaim)
	}
	if fixture.fake.desktopGrants != 0 || fixture.fake.mobileGrants != 0 {
		t.Fatalf("probe called login grants desktop=%d mobile=%d, want 0/0",
			fixture.fake.desktopGrants, fixture.fake.mobileGrants)
	}
	if fixture.fake.settingCalls != 1 {
		t.Fatalf("setting calls = %d, want 1", fixture.fake.settingCalls)
	}
}

func TestRaccoonDailyPointsProbeClaimable(t *testing.T) {
	fixture := newPointsFixture(t)
	clearDailyGrantBills(fixture.fake)
	fixture.fake.update(func(f *pointsFake) {
		f.dailyPointClaim = map[string]any{"enabled": true, "status": "claimable"}
	})
	summary, err := fixture.p.DailyActive(context.Background(), fixture.uid, false)
	if err != nil {
		t.Fatalf("DailyActive: %v", err)
	}
	if summary.OK || len(summary.Results) != 1 {
		t.Fatalf("summary = %+v, want not-ok claimable result", summary)
	}
	result := summary.Results[0]
	if result.OK || result.Status != "claimable" || result.Granted {
		t.Fatalf("claimable probe = %+v, want not-ok/claimable", result)
	}
	if !strings.Contains(result.Message, "待领取") {
		t.Fatalf("claimable message = %q", result.Message)
	}
	if fixture.fake.desktopGrants != 0 || fixture.fake.mobileGrants != 0 {
		t.Fatalf("probe called login grants desktop=%d mobile=%d, want 0/0",
			fixture.fake.desktopGrants, fixture.fake.mobileGrants)
	}
}

func TestRaccoonDailyPointsProbePending(t *testing.T) {
	fixture := newPointsFixture(t)
	clearDailyGrantBills(fixture.fake)
	fixture.fake.update(func(f *pointsFake) { f.dailyGrantOnSetting = false })
	summary, err := fixture.p.DailyActive(context.Background(), fixture.uid, false)
	if err != nil {
		t.Fatalf("DailyActive: %v", err)
	}
	if summary.OK || len(summary.Results) != 1 {
		t.Fatalf("summary = %+v, want not-ok pending result", summary)
	}
	result := summary.Results[0]
	if result.OK || result.Status != "pending" || result.Granted || result.Points != 0 {
		t.Fatalf("pending probe = %+v, want not-ok/pending", result)
	}
	if !strings.Contains(result.Message, "尚未探测到今日每日积分") {
		t.Fatalf("pending message = %q", result.Message)
	}
	if fixture.fake.desktopGrants != 0 || fixture.fake.mobileGrants != 0 {
		t.Fatalf("probe called login grants desktop=%d mobile=%d, want 0/0",
			fixture.fake.desktopGrants, fixture.fake.mobileGrants)
	}
}

func TestRaccoonCreditExhaustedCoolsForCreditWindow(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	p := fixedPool(t, now, Config{MaxConcurrent: 1}, "a")
	a := p.Get("a")
	if err := p.NoteCreditExhausted(a, "余额不足"); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	until := a.State.CoolUntil
	a.mu.Unlock()
	if got := until.Sub(now); got != 12*time.Hour {
		t.Fatalf("credit cooldown = %v, want 12h", got)
	}
	if accountDisabled(a) {
		t.Fatal("credit exhaustion must cool, not permanently disable, the account")
	}
}
