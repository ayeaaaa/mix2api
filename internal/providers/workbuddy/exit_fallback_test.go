package workbuddy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/core/scheduler"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/settings"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

// ---------------------------------------------------------------------------
// Model translation
// ---------------------------------------------------------------------------

func TestExitModelTranslation(t *testing.T) {
	cases := []struct {
		name   string
		from   string
		to     string
		model  string
		want   string
		wantOK bool
	}{
		{
			name:   "codearts 1017 suffix maps to peer base",
			from:   realmIntl,
			to:     realmCN,
			model:  "deepseek-v4.1-flash-1017",
			want:   "deepseek-v4.1-flash",
			wantOK: true,
		},
		{
			name:   "codearts 9999 suffix maps to peer base",
			from:   realmIntl,
			to:     realmCN,
			model:  "deepseek-v4.1-flash-9999",
			want:   "deepseek-v4.1-flash",
			wantOK: true,
		},
		{
			name:   "intl renamed build maps to cn base",
			from:   realmIntl,
			to:     realmCN,
			model:  "deepseek-v4.1-flash-sg",
			want:   "deepseek-v4.1-flash",
			wantOK: true,
		},
		{
			name:   "exact model present in target catalog",
			from:   realmCN,
			to:     realmIntl,
			model:  "deepseek-v4.1-flash",
			want:   "deepseek-v4.1-flash",
			wantOK: true,
		},
		{
			name:   "target catalog gate rejects intl-only model",
			from:   realmIntl,
			to:     realmCN,
			model:  "gpt-6-astra",
			want:   "",
			wantOK: false,
		},
		{
			name:   "target catalog gate rejects suffixed intl-only model",
			from:   realmIntl,
			to:     realmCN,
			model:  "gpt-6-astra-1017",
			want:   "",
			wantOK: false,
		},
		{
			name:   "unknown realm is rejected",
			from:   "gateway",
			to:     realmCN,
			model:  "deepseek-v4.1-flash",
			want:   "",
			wantOK: false,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, ok := resolveExitModel(testCase.from, testCase.to, testCase.model)
			if got != testCase.want || ok != testCase.wantOK {
				t.Fatalf("resolveExitModel(%q, %q, %q) = (%q, %v), want (%q, %v)",
					testCase.from, testCase.to, testCase.model, got, ok, testCase.want, testCase.wantOK)
			}
		})
	}
}

func TestExitModelTranslationUsesLiveTargetCatalog(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "intl-live", realmIntl, map[string]any{"product": productDesktop})
	writeChatAccount(t, dir, "cn-live", realmCN, map[string]any{"product": productDesktop})
	intl, _ := newPoolProvider(t, realmIntl, dir)
	cn, _ := newPoolProvider(t, realmCN, dir)
	intl.SetPeer(cn)
	cn.storeCatalog([]catalogEntry{{ID: "live-only-model", Meta: map[string]any{"credits": "x1.00"}}}, "remote", time.Now(), nil)

	got, ok := intl.resolveExitModel(realmIntl, realmCN, "live-only-model-1017")
	if !ok || got != "live-only-model" {
		t.Fatalf("live target translation = (%q, %v), want (live-only-model, true)", got, ok)
	}
	if _, ok := intl.resolveExitModel(realmIntl, realmCN, "other-live-model-9999"); ok {
		t.Fatal("live target translation accepted a model outside the target catalog")
	}
}

// ---------------------------------------------------------------------------
// Cross-provider Raccoon target
// ---------------------------------------------------------------------------

type fakeExitFallback struct {
	model    string
	ready    bool
	opened   int
	requests []providers.ChatRequest
}

func (f *fakeExitFallback) ID() string    { return "raccoon" }
func (f *fakeExitFallback) Realm() string { return "raccoon" }
func (f *fakeExitFallback) Overview(context.Context, bool) (any, error) {
	return nil, nil
}
func (f *fakeExitFallback) Health(context.Context, bool) (providers.Health, error) {
	return nil, nil
}
func (f *fakeExitFallback) Models(context.Context, bool) ([]providers.Model, error) {
	return []providers.Model{{"id": f.model}}, nil
}
func (f *fakeExitFallback) OpenChat(_ context.Context, req providers.ChatRequest) (providers.ChatStream, error) {
	f.opened++
	f.requests = append(f.requests, req)
	return &stubChatStream{}, nil
}
func (f *fakeExitFallback) Routes() []providers.Route { return nil }
func (f *fakeExitFallback) Jobs() []scheduler.Job     { return nil }
func (f *fakeExitFallback) ResolveFallbackModel(string) (string, bool) {
	if f.model == "" {
		return "", false
	}
	return f.model, true
}
func (f *fakeExitFallback) ReadyForModel(string) bool { return f.ready }

type stubChatStream struct{}

func (s *stubChatStream) Next() ([]byte, error) { return nil, io.EOF }
func (s *stubChatStream) Close() error          { return nil }

func TestExitFallbackChainIncludesRaccoonCandidate(t *testing.T) {
	dir := t.TempDir()
	writeChatAccount(t, dir, "intl-raccoon", realmIntl, map[string]any{"product": productDesktop})
	intl, _ := newPoolProvider(t, realmIntl, dir)
	external := &fakeExitFallback{model: "sn-kimi-k3", ready: true}
	intl.SetRaccoonFallback(external)
	cfg := Config{Enabled: true, RealmFallbackChain: []string{"raccoon"}}

	primaryErr := &APIError{Kind: KindRateLimited, Status: http.StatusTooManyRequests, Message: "rate limited"}
	targets := intl.exitFallbackTargets(providers.ChatRequest{}, "kimi-k3", primaryErr, cfg)
	if len(targets) != 1 {
		t.Fatalf("targets = %#v, want one Raccoon target", targets)
	}
	if targets[0].external != external || targets[0].model != "sn-kimi-k3" {
		t.Fatalf("target = %#v", targets[0])
	}

	// A target with no ready account or no matching model is skipped.
	external.ready = false
	if targets := intl.exitFallbackTargets(providers.ChatRequest{}, "kimi-k3", primaryErr, cfg); len(targets) != 0 {
		t.Fatalf("unready Raccoon target = %#v", targets)
	}
	external.ready = true
	external.model = ""
	if targets := intl.exitFallbackTargets(providers.ChatRequest{}, "kimi-k3", primaryErr, cfg); len(targets) != 0 {
		t.Fatalf("unknown-model Raccoon target = %#v", targets)
	}
}

func TestExitFallbackRaccoonSendsTranslatedRawModel(t *testing.T) {
	fixture := newExitFallbackFixture(t, map[string]any{
		"realm_fallback_chain": []any{"raccoon"},
	}, nil)
	external := &fakeExitFallback{model: "sn-kimi-k3", ready: true}
	fixture.intl.SetRaccoonFallback(external)

	req := chatRequest(t, "kimi-k3", map[string]any{
		"model":    "kimi-k3",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	originalRaw := req.Raw

	stream, err := fixture.intl.OpenChat(context.Background(), req)
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()

	if len(external.requests) != 1 {
		t.Fatalf("raccoon fallback opens = %d, want 1", len(external.requests))
	}
	got := external.requests[0]
	if got.Model != "sn-kimi-k3" {
		t.Fatalf("raccoon Model = %q, want sn-kimi-k3", got.Model)
	}
	var wireModel string
	if err := json.Unmarshal(got.Raw["model"], &wireModel); err != nil {
		t.Fatalf("decode raccoon Raw[model]: %v", err)
	}
	if wireModel != "sn-kimi-k3" {
		t.Fatalf("raccoon Raw[model] = %q, want sn-kimi-k3", wireModel)
	}
	if original := string(originalRaw["model"]); original != `"kimi-k3"` {
		t.Fatalf("original request Raw[model] mutated to %s, want \"kimi-k3\"", original)
	}
}

func TestRealmFallbackChainKeepsRaccoon(t *testing.T) {
	cfg := normalizeConfig(map[string]any{
		"realm_fallback_chain": []any{"raccoon", "cn", "raccoon", "bogus"},
	}, realmIntl)
	if got := strings.Join(cfg.RealmFallbackChain, ","); got != "raccoon,cn" {
		t.Fatalf("chain = %q, want raccoon,cn", got)
	}
}

func TestExitFallbackChainConfigOrderAndDedupe(t *testing.T) {
	raw := map[string]any{
		"realm_fallback_chain": []any{"cn", "intl", " CN ", "cn", "bogus", "intl"},
	}
	intl := normalizeConfig(raw, realmIntl)
	if got := strings.Join(intl.RealmFallbackChain, ","); got != "cn,intl" {
		t.Fatalf("intl chain = %v, want [cn intl] (self kept, invalid dropped, deduped)", intl.RealmFallbackChain)
	}
	cn := normalizeConfig(raw, realmCN)
	if got := strings.Join(cn.RealmFallbackChain, ","); got != "cn,intl" {
		t.Fatalf("cn chain = %v, want [cn intl]", cn.RealmFallbackChain)
	}

	dir := t.TempDir()
	writePoolSettings(t, dir, map[string]any{})
	store := config.New(filepath.Join(dir, "settings.json"))
	saved, err := SaveConfig(store, realmIntl, map[string]any{
		"realm_fallback_chain": []any{"cn", "cn", "intl"},
	})
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if got := strings.Join(saved.RealmFallbackChain, ","); got != "cn,intl" {
		t.Fatalf("saved chain = %v, want [cn intl]", saved.RealmFallbackChain)
	}
	if got := strings.Join(LoadConfig(store, realmIntl).RealmFallbackChain, ","); got != "cn,intl" {
		t.Fatalf("reloaded chain = %v, want [cn intl]", LoadConfig(store, realmIntl).RealmFallbackChain)
	}
	// The chain is global: a nested save must keep the top-level key in sync
	// so both realm contributors expose the same value.
	settings, err := store.Load()
	if err != nil {
		t.Fatalf("load settings: %v", err)
	}
	top, _ := settings["realm_fallback_chain"].([]any)
	if len(top) != 2 || top[0] != "cn" || top[1] != "intl" {
		t.Fatalf("top-level chain = %#v, want [cn intl]", settings["realm_fallback_chain"])
	}
}

func TestExitFallbackChainSettingsViewRoundTripAcrossRealms(t *testing.T) {
	dir := t.TempDir()
	writePoolSettings(t, dir, map[string]any{})
	intl, _ := newPoolProvider(t, realmIntl, dir)
	cn, _ := newPoolProvider(t, realmCN, dir)
	intl.SetPeer(cn)
	cn.SetPeer(intl)
	service := settings.New(settings.Service{
		Store:       intl.store,
		Providers:   []providers.Provider{intl, cn},
		AccountsDir: dir,
	})

	for _, chain := range [][]string{{"cn"}, {"intl"}, {"cn", "intl"}} {
		t.Run(strings.Join(chain, ","), func(t *testing.T) {
			if _, err := service.Save(context.Background(), map[string]any{
				"realm_fallback_chain": chain,
			}); err != nil {
				t.Fatalf("Save: %v", err)
			}
			view, err := service.View(context.Background())
			if err != nil {
				t.Fatalf("View: %v", err)
			}
			assertStringList(t, "settings view chain", view["realm_fallback_chain"], chain)

			// Both providers contribute the same top-level value; cn must not
			// overwrite intl's chain with a self-filtered copy.
			for name, provider := range map[string]*Provider{"intl": intl, "cn": cn} {
				section, err := provider.SettingsView(context.Background())
				if err != nil {
					t.Fatalf("%s SettingsView: %v", name, err)
				}
				assertStringList(t, name+" settings chain", section["realm_fallback_chain"], chain)
			}
		})
	}
}

func assertStringList(t *testing.T, name string, raw any, want []string) {
	t.Helper()
	var got []string
	switch typed := raw.(type) {
	case []string:
		got = append(got, typed...)
	case []any:
		for _, item := range typed {
			text, _ := item.(string)
			got = append(got, text)
		}
	default:
		t.Fatalf("%s = %#v, want %v", name, raw, want)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}

func TestExitFallbackChainDefaultsOff(t *testing.T) {
	cfg := normalizeConfig(nil, realmIntl)
	if len(cfg.RealmFallbackChain) != 0 {
		t.Fatalf("default chain = %v, want empty", cfg.RealmFallbackChain)
	}
	if cfg.RealmFallbackEnabled {
		t.Fatal("default realm fallback enabled")
	}
}

// ---------------------------------------------------------------------------
// Runtime chain
// ---------------------------------------------------------------------------

type exitFallbackFixture struct {
	intl     *Provider
	cn       *Provider
	intlFake *chatTestFake
	cnFake   *chatTestFake
}

func newExitFallbackFixture(t *testing.T, intlSettings map[string]any, cnSettings map[string]any) exitFallbackFixture {
	t.Helper()
	dir := t.TempDir()
	if intlSettings == nil {
		intlSettings = map[string]any{}
	}
	if cnSettings == nil {
		cnSettings = map[string]any{}
	}
	writePoolSettings(t, dir, map[string]any{
		"workbuddy": map[string]any{
			"intl": intlSettings,
			"cn":   cnSettings,
		},
	})
	writeChatAccount(t, dir, "intl-a", realmIntl, map[string]any{"product": productDesktop})
	writeChatAccount(t, dir, "cn-a", realmCN, map[string]any{"product": productDesktop})
	intl, _ := newPoolProvider(t, realmIntl, dir)
	cn, _ := newPoolProvider(t, realmCN, dir)
	intl.SetPeer(cn)
	cn.SetPeer(intl)

	intlFake := &chatTestFake{respond: func(*http.Request, []byte) (int, http.Header, []byte) {
		return http.StatusTooManyRequests, http.Header{"Content-Type": []string{"application/json"}},
			[]byte(`{"error":{"message":"usage exceeds frequency limit"}}`)
	}}
	cnFake := &chatTestFake{body: ssePayload(chatChunk("ok", "stop"), "[DONE]")}
	intl.chatBaseURL = newChatTestServer(t, intlFake).URL
	cn.chatBaseURL = newChatTestServer(t, cnFake).URL
	return exitFallbackFixture{intl: intl, cn: cn, intlFake: intlFake, cnFake: cnFake}
}

func TestExitFallbackChain(t *testing.T) {
	t.Run("chain runs when legacy switch is off", func(t *testing.T) {
		fixture := newExitFallbackFixture(t, map[string]any{
			"realm_fallback_chain": []any{"cn"},
		}, nil)
		stream, err := fixture.intl.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
			"model":    "deepseek-v4.1-flash",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		defer stream.Close()
		if calls := fixture.intlFake.snapshot(); len(calls) != 1 {
			t.Fatalf("intl calls = %d, want 1", len(calls))
		}
		if calls := fixture.cnFake.snapshot(); len(calls) != 1 {
			t.Fatalf("cn calls = %d, want 1", len(calls))
		}
		usage := chatStreamUsage(t, stream)
		if usage.Realm != realmCN || usage.Account != "cn-a" {
			t.Fatalf("usage realm/account = %q/%q, want cn/cn-a", usage.Realm, usage.Account)
		}
	})

	t.Run("duplicate and self exits do not duplicate a hop", func(t *testing.T) {
		fixture := newExitFallbackFixture(t, map[string]any{
			"realm_fallback_chain": []any{"cn", "cn", "intl"},
		}, nil)
		stream, err := fixture.intl.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
			"model":    "deepseek-v4.1-flash",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		defer stream.Close()
		if calls := fixture.cnFake.snapshot(); len(calls) != 1 {
			t.Fatalf("cn calls = %d, want exactly 1", len(calls))
		}
	})

	t.Run("translated model is sent to the target exit", func(t *testing.T) {
		fixture := newExitFallbackFixture(t, map[string]any{
			"realm_fallback_chain": []any{"cn"},
		}, nil)
		stream, err := fixture.intl.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash-1017", map[string]any{
			"model":    "deepseek-v4.1-flash-1017",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}))
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		defer stream.Close()
		calls := fixture.cnFake.snapshot()
		if len(calls) != 1 {
			t.Fatalf("cn calls = %d, want 1", len(calls))
		}
		body := decodeChatBody(t, calls[0])
		if got := strings.TrimSpace(metaText(body["model"])); got != "deepseek-v4.1-flash" {
			t.Fatalf("cn upstream model = %q, want deepseek-v4.1-flash", got)
		}
		if usage := chatStreamUsage(t, stream); usage.Model != "deepseek-v4.1-flash" {
			t.Fatalf("usage model = %q, want serving model", usage.Model)
		}
	})

	t.Run("missing target model does not fall back", func(t *testing.T) {
		fixture := newExitFallbackFixture(t, map[string]any{
			"realm_fallback_chain": []any{"cn"},
		}, nil)
		_, err := fixture.intl.OpenChat(context.Background(), chatRequest(t, "gpt-6-astra", map[string]any{
			"model":    "gpt-6-astra",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}))
		if err == nil {
			t.Fatal("OpenChat unexpectedly succeeded")
		}
		if calls := fixture.cnFake.snapshot(); len(calls) != 0 {
			t.Fatalf("missing target model fell back %d times", len(calls))
		}
	})

	t.Run("target exit must be enabled", func(t *testing.T) {
		fixture := newExitFallbackFixture(t, map[string]any{
			"realm_fallback_chain": []any{"cn"},
		}, map[string]any{"enabled": false})
		_, err := fixture.intl.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
			"model":    "deepseek-v4.1-flash",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}))
		if err == nil {
			t.Fatal("OpenChat unexpectedly succeeded")
		}
		if calls := fixture.cnFake.snapshot(); len(calls) != 0 {
			t.Fatalf("disabled target exit fell back %d times", len(calls))
		}
	})
}

func TestExitFallbackChainReverse(t *testing.T) {
	dir := t.TempDir()
	writePoolSettings(t, dir, map[string]any{
		"workbuddy": map[string]any{
			"intl": map[string]any{},
			"cn":   map[string]any{"realm_fallback_chain": []any{"intl"}},
		},
	})
	writeChatAccount(t, dir, "intl-a", realmIntl, map[string]any{"product": productDesktop})
	writeChatAccount(t, dir, "cn-a", realmCN, map[string]any{"product": productDesktop})
	intl, _ := newPoolProvider(t, realmIntl, dir)
	cn, _ := newPoolProvider(t, realmCN, dir)
	intl.SetPeer(cn)
	cn.SetPeer(intl)

	intlFake := &chatTestFake{body: ssePayload(chatChunk("ok", "stop"), "[DONE]")}
	cnFake := &chatTestFake{respond: func(*http.Request, []byte) (int, http.Header, []byte) {
		return http.StatusTooManyRequests, http.Header{"Content-Type": []string{"application/json"}},
			[]byte(`{"error":{"message":"cn throttled"}}`)
	}}
	intl.chatBaseURL = newChatTestServer(t, intlFake).URL
	cn.chatBaseURL = newChatTestServer(t, cnFake).URL

	stream, err := cn.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err != nil {
		t.Fatalf("reverse OpenChat: %v", err)
	}
	defer stream.Close()
	if calls := cnFake.snapshot(); len(calls) != 1 {
		t.Fatalf("cn calls = %d, want 1", len(calls))
	}
	if calls := intlFake.snapshot(); len(calls) != 1 {
		t.Fatalf("intl fallback calls = %d, want 1", len(calls))
	}
	usage := chatStreamUsage(t, stream)
	if usage.Realm != realmIntl || usage.Account != "intl-a" {
		t.Fatalf("reverse usage realm/account = %q/%q, want intl/intl-a", usage.Realm, usage.Account)
	}
}

func TestExitFallbackExplicitRealmSuppressesChain(t *testing.T) {
	t.Run("request flag", func(t *testing.T) {
		fixture := newExitFallbackFixture(t, map[string]any{
			"realm_fallback_chain": []any{"cn"},
		}, nil)
		req := chatRequest(t, "deepseek-v4.1-flash", map[string]any{
			"model":    "deepseek-v4.1-flash",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		// The API layer sets this when the request or API key names a realm.
		req.AllowRealmFallback = boolPointer(false)
		if _, err := fixture.intl.OpenChat(context.Background(), req); err == nil {
			t.Fatal("OpenChat unexpectedly succeeded")
		}
		if calls := fixture.cnFake.snapshot(); len(calls) != 0 {
			t.Fatalf("explicit realm request fell back %d times", len(calls))
		}
	})

	t.Run("X-Realm header", func(t *testing.T) {
		fixture := newExitFallbackFixture(t, map[string]any{
			"realm_fallback_chain": []any{"cn"},
		}, nil)
		req := chatRequest(t, "deepseek-v4.1-flash", map[string]any{
			"model":    "deepseek-v4.1-flash",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		req.Headers = http.Header{"X-Realm": []string{"intl"}}
		if _, err := fixture.intl.OpenChat(context.Background(), req); err == nil {
			t.Fatal("OpenChat unexpectedly succeeded")
		}
		if calls := fixture.cnFake.snapshot(); len(calls) != 0 {
			t.Fatalf("X-Realm request fell back %d times", len(calls))
		}
	})
}

func TestExitFallbackPreservesAllowedAccounts(t *testing.T) {
	t.Run("allowed account is the only target account used", func(t *testing.T) {
		dir := t.TempDir()
		writePoolSettings(t, dir, map[string]any{
			"workbuddy": map[string]any{
				"intl": map[string]any{"realm_fallback_chain": []any{"cn"}},
				"cn":   map[string]any{},
			},
		})
		writeChatAccount(t, dir, "intl-a", realmIntl, map[string]any{"product": productDesktop})
		writeChatAccount(t, dir, "cn-a", realmCN, map[string]any{"product": productDesktop})
		writeChatAccount(t, dir, "cn-b", realmCN, map[string]any{"product": productDesktop})
		intl, _ := newPoolProvider(t, realmIntl, dir)
		cn, _ := newPoolProvider(t, realmCN, dir)
		intl.SetPeer(cn)
		intlFake := &chatTestFake{status: http.StatusTooManyRequests, body: `{"error":{"message":"throttled"}}`}
		cnFake := &chatTestFake{body: ssePayload(chatChunk("ok", "stop"), "[DONE]")}
		intl.chatBaseURL = newChatTestServer(t, intlFake).URL
		cn.chatBaseURL = newChatTestServer(t, cnFake).URL

		req := chatRequest(t, "deepseek-v4.1-flash", map[string]any{
			"model":    "deepseek-v4.1-flash",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		req.AllowedAccounts = []string{"cn-b"}
		stream, err := intl.OpenChat(context.Background(), req)
		if err != nil {
			t.Fatalf("OpenChat: %v", err)
		}
		defer stream.Close()
		calls := cnFake.snapshot()
		if len(calls) != 1 {
			t.Fatalf("cn calls = %d, want 1", len(calls))
		}
		if auth := calls[0].Header.Get("Authorization"); !strings.Contains(auth, "cn-b") {
			t.Fatalf("fallback used unauthorized account: Authorization=%q", auth)
		}
		if usage := chatStreamUsage(t, stream); usage.Account != "cn-b" {
			t.Fatalf("usage account = %q, want cn-b", usage.Account)
		}
	})

	t.Run("allow-list without a target account never reaches upstream", func(t *testing.T) {
		fixture := newExitFallbackFixture(t, map[string]any{
			"realm_fallback_chain": []any{"cn"},
		}, nil)
		req := chatRequest(t, "deepseek-v4.1-flash", map[string]any{
			"model":    "deepseek-v4.1-flash",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		req.AllowedAccounts = []string{"intl-a"}
		if _, err := fixture.intl.OpenChat(context.Background(), req); err == nil {
			t.Fatal("OpenChat unexpectedly succeeded")
		}
		if calls := fixture.cnFake.snapshot(); len(calls) != 0 {
			t.Fatalf("allow-list leaked to cn: %d calls", len(calls))
		}
	})
}

func TestExitFallbackChainHonorsModelAllowList(t *testing.T) {
	fixture := newExitFallbackFixture(t, map[string]any{
		"realm_fallback_chain": []any{"cn"},
	}, nil)
	req := chatRequest(t, "deepseek-v4.1-flash-1017", map[string]any{
		"model":    "deepseek-v4.1-flash-1017",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	req.AllowedModels = []string{"deepseek-v4.1-flash-1017"}
	if _, err := fixture.intl.OpenChat(context.Background(), req); err == nil {
		t.Fatal("OpenChat unexpectedly succeeded")
	}
	if calls := fixture.cnFake.snapshot(); len(calls) != 0 {
		t.Fatalf("translated model bypassed the key model allow-list: %d calls", len(calls))
	}
}

func TestExitFallbackLegacySwitchStillWorks(t *testing.T) {
	fixture := newExitFallbackFixture(t, map[string]any{
		"realm_fallback_enabled": true,
	}, nil)
	stream, err := fixture.intl.OpenChat(context.Background(), chatRequest(t, "deepseek-v4.1-flash", map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	defer stream.Close()
	if calls := fixture.cnFake.snapshot(); len(calls) != 1 {
		t.Fatalf("legacy fallback cn calls = %d, want 1", len(calls))
	}
}
