package raccoon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/core/transport"
)

const task6DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) RaccoonDesktop/1.1.0 Chrome/130.0.6723.118 Electron/33.2.0 Safari/537.36"

func fixedPool(t *testing.T, now time.Time, cfg Config, uids ...string) *Pool {
	t.Helper()
	dir := t.TempDir()
	for _, uid := range uids {
		writePoolAuth(t, dir, uid, "", now.Add(time.Hour), nil)
	}
	p := mustPool(t, dir, cfg)
	p.now = func() time.Time { return now }
	return p
}

func TestRaccoonUserAgentDefaultAndOverride(t *testing.T) {
	if DefaultUserAgent != task6DefaultUserAgent {
		t.Fatalf("DefaultUserAgent = %q, want %q", DefaultUserAgent, task6DefaultUserAgent)
	}
	t.Setenv("WB_RACCOON_USER_AGENT", "")
	if got := raccoonUserAgent(); got != task6DefaultUserAgent {
		t.Fatalf("default user agent = %q", got)
	}
	t.Setenv("WB_RACCOON_USER_AGENT", "  CustomRaccoon/2.0  ")
	if got := raccoonUserAgent(); got != "CustomRaccoon/2.0" {
		t.Fatalf("override user agent = %q", got)
	}
	if got := catalogHeaders(Auth{}).Get("User-Agent"); got != "CustomRaccoon/2.0" {
		t.Fatalf("catalog user agent = %q", got)
	}
	if got := chatHeaders(Auth{}, "").Get("User-Agent"); got != "CustomRaccoon/2.0" {
		t.Fatalf("chat user agent = %q", got)
	}
	if got := dailyActiveWebHeaders(Auth{}).Get("User-Agent"); got != "CustomRaccoon/2.0" {
		t.Fatalf("daily-active user agent = %q", got)
	}
}

func TestRaccoonOutboundUserAgentDefaultAndEnv(t *testing.T) {
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer server.Close()

	client := NewHTTPClient(transport.NewClient(transport.ClientOptions{}), HTTPClientOptions{BaseURL: server.URL})
	t.Setenv("WB_RACCOON_USER_AGENT", "")
	if _, err := client.DoJSON(context.Background(), http.MethodGet, "/probe", nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WB_RACCOON_USER_AGENT", "EnvAgent/9.9")
	if _, err := client.DoJSON(context.Background(), http.MethodGet, "/probe", nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != task6DefaultUserAgent || got[1] != "EnvAgent/9.9" {
		t.Fatalf("user agents = %#v", got)
	}
}

func TestRaccoonChatUserAgent(t *testing.T) {
	p, _ := newChatPool(t, Config{Enabled: true, MaxConcurrent: 1}, "u-ua")
	fake := &chatFake{}
	server := httptest.NewServer(fake)
	defer server.Close()
	configureChatPool(t, p, server.URL)

	t.Setenv("WB_RACCOON_USER_AGENT", "")
	stream, err := p.OpenChat(context.Background(), chatRequest(chatRaw(t, map[string]any{
		"model":    "raccoon-090dd3",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}), ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	drainChat(t, stream)
	_ = stream.Close()

	t.Setenv("WB_RACCOON_USER_AGENT", "EnvChat/3.0")
	stream, err = p.OpenChat(context.Background(), chatRequest(chatRaw(t, map[string]any{
		"model":    "raccoon-090dd3",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}), ""))
	if err != nil {
		t.Fatalf("OpenChat override: %v", err)
	}
	drainChat(t, stream)
	_ = stream.Close()

	_, _, _, headers, _ := fake.snapshot()
	if len(headers) != 2 {
		t.Fatalf("chat requests = %d, want 2", len(headers))
	}
	if headers[0].Get("User-Agent") != task6DefaultUserAgent ||
		headers[1].Get("User-Agent") != "EnvChat/3.0" {
		t.Fatalf("chat user agents = %q / %q",
			headers[0].Get("User-Agent"), headers[1].Get("User-Agent"))
	}
}

func TestRaccoonBindDeviceAuthFailureReturns502(t *testing.T) {
	t.Run("device endpoint 401", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		token := makeUnsignedJWTNoT("10086", f.now.Add(2*time.Hour))
		f.importValue(t, map[string]any{
			"uid": "10086", "access_token": token, "refresh_token": "refresh-10086",
		})
		f.fake.mu.Lock()
		f.fake.deviceStatus = http.StatusUnauthorized
		f.fake.mu.Unlock()

		rec := f.do(http.MethodPost, "/raccoon/accounts/bind-device", map[string]any{"uid": "10086"})
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("bind-device 401 mapped to %d, want 502 (body=%s)", rec.Code, rec.Body)
		}
		errObject := routeErrorBody(t, decodeRouteJSON(t, rec))
		if routeInt(errObject["code"]) != http.StatusBadGateway {
			t.Fatalf("bind-device error envelope = %#v", errObject)
		}
	})

	t.Run("token refresh 401", func(t *testing.T) {
		f := newRaccoonAuthFixture(t)
		token := makeUnsignedJWTNoT("10087", f.now.Add(30*time.Second))
		f.importValue(t, map[string]any{
			"uid": "10087", "access_token": token, "refresh_token": "refresh-10087",
		})
		f.fake.mu.Lock()
		f.fake.refreshCode = http.StatusUnauthorized
		f.fake.mu.Unlock()

		rec := f.do(http.MethodPost, "/raccoon/accounts/bind-device", map[string]any{"uid": "10087"})
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("bind-device refresh 401 mapped to %d, want 502 (body=%s)", rec.Code, rec.Body)
		}
	})
}

func TestRaccoonDynamicScheduling(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()

	t.Run("affinity wins over dynamic score", func(t *testing.T) {
		p := fixedPool(t, now, Config{MaxConcurrent: 1}, "a", "b")
		p.BindSession("sess", "a")
		a, b := p.Get("a"), p.Get("b")
		a.mu.Lock()
		a.Credits = &CreditsSnapshot{Remain: 0}
		a.mu.Unlock()
		b.mu.Lock()
		b.Credits = &CreditsSnapshot{Remain: 100}
		b.mu.Unlock()

		got, err := p.Pick("", "sess", nil)
		if err != nil || got != a {
			t.Fatalf("Pick affinity = %v, %v; want a", accountUID(t, got), err)
		}
	})

	t.Run("zero credit sinks below funded account", func(t *testing.T) {
		p := fixedPool(t, now, Config{MaxConcurrent: 1}, "a", "b")
		a, b := p.Get("a"), p.Get("b")
		a.mu.Lock()
		a.Credits = &CreditsSnapshot{Remain: 0}
		a.mu.Unlock()
		b.mu.Lock()
		b.Credits = &CreditsSnapshot{Remain: 100}
		b.mu.Unlock()

		got, err := p.Pick("", "", nil)
		if err != nil || got != b {
			t.Fatalf("Pick zero-credit = %v, %v; want b", accountUID(t, got), err)
		}
	})

	t.Run("recent 429 penalizes account for ten minutes", func(t *testing.T) {
		p := fixedPool(t, now, Config{MaxConcurrent: 1}, "a", "b")
		a, b := p.Get("a"), p.Get("b")
		a.mu.Lock()
		a.record429Locked(now)
		a.record429Locked(now.Add(-time.Minute))
		a.mu.Unlock()

		got, err := p.Pick("", "", nil)
		if err != nil || got != b {
			t.Fatalf("Pick after 429 = %v, %v; want b", accountUID(t, got), err)
		}

		fresh := fixedPool(t, now, Config{MaxConcurrent: 1}, "a", "b")
		old := fresh.Get("a")
		old.mu.Lock()
		old.record429Locked(now.Add(-11 * time.Minute))
		old.mu.Unlock()
		got, err = fresh.Pick("", "", nil)
		if err != nil || got != old {
			t.Fatalf("Pick after expired 429 = %v, %v; want a", accountUID(t, got), err)
		}
	})

	t.Run("remaining credits weight one-minute RPM", func(t *testing.T) {
		p := fixedPool(t, now, Config{MaxConcurrent: 1}, "a", "b")
		a, b := p.Get("a"), p.Get("b")
		a.mu.Lock()
		a.Credits = &CreditsSnapshot{Remain: 200}
		for i := 0; i < 5; i++ {
			a.recordRequestLocked(now)
		}
		a.mu.Unlock()
		b.mu.Lock()
		b.Credits = &CreditsSnapshot{Remain: 50}
		b.recordRequestLocked(now)
		b.mu.Unlock()

		// Raw RPM favors b (1 vs 5), but a's credit weight (1.6x) beats
		// b's floor weight (0.5x): 6/1.6=3.75 < 2/0.5=4.0.
		got, err := p.Pick("", "", nil)
		if err != nil || got != a {
			t.Fatalf("Pick credit-weighted RPM = %v, %v; want a", accountUID(t, got), err)
		}
	})

	t.Run("concurrency load ratio breaks active tie", func(t *testing.T) {
		p := fixedPool(t, now, Config{MaxConcurrent: 4}, "a", "b")
		a, b := p.Get("a"), p.Get("b")
		a.setMaxConcurrent(2)
		if !p.Acquire(a) || !p.Acquire(b) {
			t.Fatal("could not acquire both accounts")
		}
		got, err := p.Pick("", "", nil)
		if err != nil || got != b {
			t.Fatalf("Pick load ratio = %v, %v; want b", accountUID(t, got), err)
		}
	})
}

func TestRaccoonRateLimitModelScopeAndEscalation(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	p := fixedPool(t, now, Config{MaxConcurrent: 1}, "a")
	p.rateJitterFloat64 = func() float64 { return 0.5 }
	a := p.Get("a")

	if err := p.NoteRateLimit(a, "slow down", "model-1"); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	accountCool := a.State.CoolUntil
	modelCooling := a.modelCoolingLocked("model-1", now)
	otherCooling := a.modelCoolingLocked("model-2", now)
	rateCount := a.rateErrCount
	recent429 := a.recent429CountLocked(now)
	a.mu.Unlock()
	if !accountCool.IsZero() {
		t.Fatalf("first 429 set account cooldown %v, want model-only", accountCool)
	}
	if !modelCooling || otherCooling {
		t.Fatalf("model cooling = %v/%v, want model-1 only", modelCooling, otherCooling)
	}
	if rateCount != 1 || recent429 != 1 {
		t.Fatalf("rate state = count %d recent %d, want 1/1", rateCount, recent429)
	}
	if _, err := p.Pick("model-1", "", nil); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("Pick cooling model = %v, want ErrNoAccount", err)
	}
	if got, err := p.Pick("model-2", "", nil); err != nil || got != a {
		t.Fatalf("Pick other model = %v, %v; want a", accountUID(t, got), err)
	}

	if err := p.NoteRateLimit(a, "slow down again", "model-1"); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	delay := a.State.CoolUntil.Sub(now)
	rateCount = a.rateErrCount
	a.mu.Unlock()
	if rateCount != 2 {
		t.Fatalf("rate count = %d, want 2", rateCount)
	}
	if delay < 119*time.Second || delay > 121*time.Second {
		t.Fatalf("second 429 delay = %v, want ~120s", delay)
	}
	if _, err := p.Pick("model-2", "", nil); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("Pick after account escalation = %v, want ErrNoAccount", err)
	}

	if err := p.NoteSuccess(a, "model-1"); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	rateCount = a.rateErrCount
	modelCooling = a.modelCoolingLocked("model-1", now)
	a.mu.Unlock()
	if rateCount != 0 || modelCooling {
		t.Fatalf("NoteSuccess did not reset rate state: count=%d cooling=%v", rateCount, modelCooling)
	}
}

func TestRaccoonRateLimitEscalationJitterBounds(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	cases := []struct {
		name    string
		jitter  float64
		maxSec  float64
		capSet  bool
		wantSec []float64
	}{
		{
			name: "lower jitter default cap", jitter: 0.0,
			wantSec: []float64{51, 102, 204, 408, 510, 510},
		},
		{
			name: "upper jitter default cap", jitter: 1.0,
			wantSec: []float64{69, 138, 276, 552, 600, 600},
		},
		{
			name: "configured cap", jitter: 0.5, maxSec: 200, capSet: true,
			wantSec: []float64{60, 120, 200, 200, 200, 200},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{MaxConcurrent: 1}
			if tc.capSet {
				cfg.SoftCooldownMaxSeconds = tc.maxSec
			}
			p := fixedPool(t, now, cfg, "a")
			p.rateJitterFloat64 = func() float64 { return tc.jitter }
			a := p.Get("a")
			for index, wantSec := range tc.wantSec {
				if err := p.NoteRateLimit(a, "slow down", "model"); err != nil {
					t.Fatal(err)
				}
				a.mu.Lock()
				until := a.modelCoolUntil["model"]
				a.mu.Unlock()
				delay := until.Sub(now)
				want := time.Duration(wantSec * float64(time.Second))
				if delay < want-time.Millisecond || delay > want+time.Millisecond {
					t.Fatalf("429 #%d delay = %v, want %v", index+1, delay, want)
				}
			}
		})
	}
}

func TestConfigSoftCooldownMaxSeconds(t *testing.T) {
	store := config.New(filepath.Join(t.TempDir(), "settings.json"))
	if got := LoadConfig(store).SoftCooldownMaxSeconds; got != 600 {
		t.Fatalf("default soft_cooldown_max_seconds = %v, want 600", got)
	}
	got, err := SaveConfig(store, map[string]any{"soft_cooldown_max_seconds": 120})
	if err != nil {
		t.Fatal(err)
	}
	if got.SoftCooldownMaxSeconds != 120 {
		t.Fatalf("saved soft_cooldown_max_seconds = %v, want 120", got.SoftCooldownMaxSeconds)
	}
	got, err = SaveConfig(store, map[string]any{"soft_cooldown_max_seconds": 999999})
	if err != nil {
		t.Fatal(err)
	}
	if got.SoftCooldownMaxSeconds != 86400 {
		t.Fatalf("clamped soft_cooldown_max_seconds = %v, want 86400", got.SoftCooldownMaxSeconds)
	}
	got, err = SaveConfig(store, map[string]any{"soft_cooldown_max_seconds": -1})
	if err != nil {
		t.Fatal(err)
	}
	if got.SoftCooldownMaxSeconds != 0 {
		t.Fatalf("negative soft_cooldown_max_seconds = %v, want 0", got.SoftCooldownMaxSeconds)
	}
}

func TestChat429BackoffBeforeSwitchingAccounts(t *testing.T) {
	p, tokens := newChatPool(t, Config{Enabled: true, MaxConcurrent: 1}, "u-rate-a", "u-rate-b")
	fake := &chatFake{
		statusByToken: map[string]int{tokens["u-rate-a"]: http.StatusTooManyRequests},
		errorMessage:  "slow down",
	}
	server := httptest.NewServer(fake)
	defer server.Close()
	configureChatPool(t, p, server.URL)

	var sleeps []time.Duration
	p.rateRetrySleep = func(_ context.Context, delay time.Duration) error {
		sleeps = append(sleeps, delay)
		return nil
	}
	p.rateRetryFloat64 = func() float64 { return 0.5 }

	stream, err := p.OpenChat(context.Background(), chatRequest(chatRaw(t, map[string]any{
		"model":    "raccoon-090dd3",
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	}), ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	drainChat(t, stream)
	_ = stream.Close()

	if len(sleeps) != 1 || sleeps[0] != 250*time.Millisecond {
		t.Fatalf("429 backoff sleeps = %v, want [250ms]", sleeps)
	}
	first, second := p.Get("u-rate-a"), p.Get("u-rate-b")
	first.mu.Lock()
	modelCooling := first.modelCoolingLocked("raccoon-090dd3", time.Now())
	accountCool := first.State.CoolUntil
	rateCount := first.rateErrCount
	first.mu.Unlock()
	if !modelCooling || !accountCool.IsZero() || rateCount != 1 {
		t.Fatalf("first 429 state = model %v account %v count %d", modelCooling, accountCool, rateCount)
	}
	if activeConcurrent(first) != 0 || activeConcurrent(second) != 0 {
		t.Fatal("429 failover leaked a concurrency slot")
	}
}

func newTask6MediaProvider(t *testing.T, handler http.HandlerFunc) (*Provider, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	now := time.Now()
	for _, uid := range []string{"u-media-a", "u-media-b"} {
		writePoolAuth(t, dir, uid, "", now.Add(time.Hour), nil)
	}
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := SaveConfig(store, map[string]any{
		"enabled":       true,
		"media_enabled": true,
	}); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	upstream := httptest.NewServer(handler)
	t.Cleanup(upstream.Close)
	pool := mustPool(t, dir, Config{Enabled: true, MaxConcurrent: 1})
	configureChatPool(t, pool, upstream.URL)
	tokens := map[string]string{}
	for _, uid := range []string{"u-media-a", "u-media-b"} {
		tokens[uid] = chatAccountToken(t, pool, uid)
	}
	return &Provider{
		store:       store,
		accountsDir: dir,
		pool:        pool,
		baseURL:     upstream.URL,
		now:         time.Now,
	}, tokens
}

func TestRaccoonImage429BackoffAndSlotRelease(t *testing.T) {
	var tokens map[string]string
	p, tokens := newTask6MediaProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+tokens["u-media-a"] {
			writeCatalogJSON(w, http.StatusTooManyRequests, map[string]any{"message": "slow down"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":1700000000,"data":[{"url":"https://cdn.example/out.png"}]}`))
	})
	var sleeps []time.Duration
	p.pool.rateRetrySleep = func(_ context.Context, delay time.Duration) error {
		sleeps = append(sleeps, delay)
		return nil
	}
	p.pool.rateRetryFloat64 = func() float64 { return 0.5 }

	result, err := p.GenerateImage(context.Background(), mediaRequest(
		"raccoon-image-gen", "x", map[string]any{"prompt": "x", "size": "1024x1024"},
	))
	if err != nil {
		t.Fatalf("GenerateImage: %v", err)
	}
	if result.Account != "u-media-b" {
		t.Fatalf("image account = %q, want u-media-b", result.Account)
	}
	if len(sleeps) != 1 || sleeps[0] != 250*time.Millisecond {
		t.Fatalf("image 429 backoff sleeps = %v, want [250ms]", sleeps)
	}
	first, second := p.pool.Get("u-media-a"), p.pool.Get("u-media-b")
	first.mu.Lock()
	modelCooling := first.modelCoolingLocked(raccoonImageModelID, time.Now())
	first.mu.Unlock()
	if !modelCooling {
		t.Fatal("image 429 did not set model-scoped cooldown")
	}
	if activeConcurrent(first) != 0 || activeConcurrent(second) != 0 {
		t.Fatal("image 429 failover leaked a concurrency slot")
	}
}

func TestRaccoonImageErrorReleasesSlot(t *testing.T) {
	p, _ := newTask6MediaProvider(t, func(w http.ResponseWriter, r *http.Request) {
		writeCatalogJSON(w, http.StatusInternalServerError, map[string]any{"message": "boom"})
	})
	if _, err := p.GenerateImage(context.Background(), mediaRequest(
		"raccoon-image-gen", "x", map[string]any{"prompt": "x", "size": "1024x1024"},
	)); err == nil {
		t.Fatal("GenerateImage succeeded on HTTP 500")
	}
	for _, uid := range []string{"u-media-a", "u-media-b"} {
		if got := activeConcurrent(p.pool.Get(uid)); got != 0 {
			t.Fatalf("%s slot after error = %d, want 0", uid, got)
		}
	}
}
