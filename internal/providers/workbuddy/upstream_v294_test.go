package workbuddy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

func TestDesktopChatCompatConfigPersistsThroughSettings(t *testing.T) {
	store := config.New(filepath.Join(t.TempDir(), "settings.json"))
	provider, err := New(realmIntl, store)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := provider.SaveSettings(context.Background(), map[string]any{"desktop_chat_compat": true}); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	for _, realm := range []string{realmIntl, realmCN} {
		if cfg := LoadConfig(store, realm); !cfg.DesktopChatCompat {
			t.Fatalf("%s desktop_chat_compat was not persisted", realm)
		}
	}
	view, err := provider.SettingsView(context.Background())
	if err != nil {
		t.Fatalf("SettingsView: %v", err)
	}
	if view["desktop_chat_compat"] != true {
		t.Fatalf("settings view desktop_chat_compat = %#v, want true", view["desktop_chat_compat"])
	}
}

func TestJobsRetireIntlDailyActivityAndLimitReportToCN(t *testing.T) {
	f := newJobsFixture(t)
	jobs := jobsByName(t, f.intl)
	if _, ok := jobs["workbuddy-daily-activity"]; ok {
		t.Fatal("workbuddy-daily-activity must be removed after upstream retired intl daily activity")
	}
	reportJob, ok := jobs["workbuddy-report-activity"]
	if !ok {
		t.Fatal("workbuddy-report-activity missing")
	}
	if reportJob.realm != jobRealmCN {
		t.Fatalf("report activity realm = %v, want CN only", reportJob.realm)
	}

	f.addTaskAccount(t, "cn-report-only", true, true, false)
	f.addIntlTaskAccount(t, "intl-no-report", true, true)
	report, err := reportJob.RunForce(context.Background())
	if err != nil {
		t.Fatalf("report job: %v", err)
	}
	if report.Checked != 1 || report.Succeeded != 1 {
		t.Fatalf("report = %+v, want only the CN account checked and succeeded", report)
	}
	if calls := f.fake.count(http.MethodPost, "/v2/report"); calls != 1 {
		t.Fatalf("report calls = %d, want 1 (intl must not be reported by scheduler)", calls)
	}
}

func TestDeviceTokenFiveLayerPrecedenceAndTTL(t *testing.T) {
	dir := t.TempDir()
	oldClock := deviceTokenClock
	now := time.Unix(2000, 0)
	deviceTokenClock = func() time.Time { return now }
	defer func() {
		deviceTokenClock = oldClock
		ResetDeviceTokenCache()
	}()
	ResetDeviceTokenCache()

	tokenFile := filepath.Join(dir, "device_token.txt")
	if err := os.WriteFile(tokenFile, []byte("file-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, dir, map[string]any{
		"upstream": map[string]any{
			"device_token":      "static-token",
			"device_token_file": tokenFile,
		},
	})
	if err := SetPushedDeviceToken(dir, "global-token", "", 0); err != nil {
		t.Fatal(err)
	}
	if err := SetPushedDeviceToken(dir, "account-push-token", "u-1", 0); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name         string
		accountToken string
		want         string
		wantSource   string
	}{
		{"per-uid push wins", "account-json-token", "account-push-token", "push-account"},
	}
	for _, tc := range cases {
		got, source := resolveDeviceTokenWithSource(dir, "cn", "u-1", tc.accountToken)
		if got != tc.want || source != tc.wantSource {
			t.Fatalf("%s: token=%q source=%q, want %q/%q", tc.name, got, source, tc.want, tc.wantSource)
		}
	}

	if err := ClearPushedDeviceToken(dir, "u-1", false); err != nil {
		t.Fatal(err)
	}
	ResetDeviceTokenCache()
	if got, source := resolveDeviceTokenWithSource(dir, "cn", "u-1", "account-json-token"); got != "file-token" || source != "file" {
		t.Fatalf("file layer = %q/%q, want file-token/file", got, source)
	}

	if err := os.Remove(tokenFile); err != nil {
		t.Fatal(err)
	}
	ResetDeviceTokenCache()
	if got, source := resolveDeviceTokenWithSource(dir, "cn", "u-1", "account-json-token"); got != "global-token" || source != "push-global" {
		t.Fatalf("global push layer = %q/%q, want global-token/push-global", got, source)
	}

	if err := ClearPushedDeviceToken(dir, "", false); err != nil {
		t.Fatal(err)
	}
	ResetDeviceTokenCache()
	if got, source := resolveDeviceTokenWithSource(dir, "cn", "u-1", "account-json-token"); got != "account-json-token" || source != "account" {
		t.Fatalf("account layer = %q/%q, want account-json-token/account", got, source)
	}
	if got, source := resolveDeviceTokenWithSource(dir, "cn", "u-1", ""); got != "static-token" || source != "static" {
		t.Fatalf("static layer = %q/%q, want static-token/static", got, source)
	}

	// 5s TTL: rotated file is visible only after the cache expires.
	if err := os.WriteFile(tokenFile, []byte("file-v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	ResetDeviceTokenCache()
	now = time.Unix(3000, 0)
	writeSettings(t, dir, map[string]any{"upstream": map[string]any{"device_token_file": tokenFile}})
	ResetDeviceTokenCache()
	if got, _ := resolveDeviceTokenWithSource(dir, "cn", "u-1", ""); got != "file-v1" {
		t.Fatalf("initial file = %q", got)
	}
	if err := os.WriteFile(tokenFile, []byte("file-v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	now = time.Unix(3004, 0)
	if got, _ := resolveDeviceTokenWithSource(dir, "cn", "u-1", ""); got != "file-v1" {
		t.Fatalf("file inside 5s TTL = %q, want cached file-v1", got)
	}
	now = time.Unix(3006, 0)
	if got, _ := resolveDeviceTokenWithSource(dir, "cn", "u-1", ""); got != "file-v2" {
		t.Fatalf("file after 5s TTL = %q, want file-v2", got)
	}
}

func TestDeviceTokenDirectoryStrictIntlAndSizeLimit(t *testing.T) {
	dir := t.TempDir()
	oldClock := deviceTokenClock
	now := time.Unix(4000, 0)
	deviceTokenClock = func() time.Time { return now }
	defer func() {
		deviceTokenClock = oldClock
		ResetDeviceTokenCache()
	}()
	ResetDeviceTokenCache()

	tokenDir := filepath.Join(dir, "tokens")
	if err := os.MkdirAll(tokenDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tokenDir, "u-a.txt"), []byte("token-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, dir, map[string]any{
		"upstream": map[string]any{
			"device_token":      "static-token",
			"device_token_file": tokenDir,
		},
	})
	if err := SetPushedDeviceToken(dir, "global-token", "", 0); err != nil {
		t.Fatal(err)
	}
	if got, source := resolveDeviceTokenWithSource(dir, "cn", "u-a", ""); got != "token-a" || source != "file-account" {
		t.Fatalf("directory known uid = %q/%q, want token-a/file-account", got, source)
	}
	// Directory mode is strict no-fallback for a known UID missing its file.
	if got, source := resolveDeviceTokenWithSource(dir, "cn", "u-missing", ""); got != "" || source != "none" {
		t.Fatalf("directory missing uid = %q/%q, want empty/none", got, source)
	}

	// Intl is off by default and opt-in via upstream.device_token_intl.
	if got := ResolveDeviceTokenForAccount(dir, "intl", "u-a", ""); got != "" {
		t.Fatalf("intl device token default = %q, want empty", got)
	}
	writeSettings(t, dir, map[string]any{
		"upstream": map[string]any{
			"device_token":      "static-token",
			"device_token_file": tokenDir,
			"device_token_intl": true,
		},
	})
	ResetDeviceTokenCache()
	if got := ResolveDeviceTokenForAccount(dir, "intl", "u-a", ""); got != "token-a" {
		t.Fatalf("intl opt-in device token = %q, want token-a", got)
	}

	// 128 KiB tokens are accepted (previous 1 KiB cap rejected real v3 tokens).
	if err := ClearPushedDeviceToken(dir, "", false); err != nil {
		t.Fatal(err)
	}
	ResetDeviceTokenCache()
	bigFile := filepath.Join(dir, "big-token")
	big := strings.Repeat("x", 38000)
	if err := os.WriteFile(bigFile, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, dir, map[string]any{"upstream": map[string]any{"device_token_file": bigFile}})
	ResetDeviceTokenCache()
	if got, _ := resolveDeviceTokenWithSource(dir, "cn", "", ""); got != big {
		t.Fatalf("38KB token file length = %d, want %d", len(got), len(big))
	}
	over := strings.Repeat("x", maxDeviceToken+1)
	if err := os.WriteFile(bigFile, []byte(over), 0o600); err != nil {
		t.Fatal(err)
	}
	ResetDeviceTokenCache()
	if got, _ := resolveDeviceTokenWithSource(dir, "cn", "", ""); got != "" {
		t.Fatalf("oversized token file was accepted: %d bytes", len(got))
	}
}

func TestDeviceTokenPushRoutesAndStateFile(t *testing.T) {
	f := newJobsFixture(t)
	body := `{"token":"pushed-token","uid":"u-push","ttl_seconds":60}`
	req := httptest.NewRequest(http.MethodPut, "/settings/device-token", strings.NewReader(body))
	rec := httptest.NewRecorder()
	f.intl.handleDeviceTokenPut(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("put status = %d body=%s", rec.Code, rec.Body)
	}
	statePath := filepath.Join(f.dir, deviceTokenPushFile)
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("pushed state file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("pushed state mode = %v, want 0600", info.Mode().Perm())
	}
	raw, _ := os.ReadFile(statePath)
	if !strings.Contains(string(raw), "pushed-token") {
		t.Fatalf("pushed state missing token: %s", raw)
	}
	getReq := httptest.NewRequest(http.MethodGet, "/settings/device-token?uid=u-push", nil)
	getRec := httptest.NewRecorder()
	f.intl.handleDeviceTokenGet(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("get status = %d body=%s", getRec.Code, getRec.Body)
	}
	if strings.Contains(getRec.Body.String(), "pushed-token") {
		t.Fatalf("status leaked raw token: %s", getRec.Body)
	}
	delReq := httptest.NewRequest(http.MethodDelete, "/settings/device-token?uid=u-push", nil)
	delRec := httptest.NewRecorder()
	f.intl.handleDeviceTokenDelete(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", delRec.Code, delRec.Body)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("empty pushed state file was not removed: %v", err)
	}
}

func TestIdentity513DefaultsHeadersAndBodyExtras(t *testing.T) {
	defaults := DefaultVersions()
	if defaults.DesktopIntl != "5.13.4" || defaults.DesktopCN != "5.13.2" ||
		defaults.DesktopCLI != "2.185.0" || defaults.CLI != "2.192.0" ||
		defaults.VSCodeProduct != "5.1.46889733" || defaults.VSCodeIDE != "1.151.1" ||
		defaults.Node != "v22.21.1" {
		t.Fatalf("default versions = %+v", defaults)
	}
	if got, want := desktopUA("intl"), "WorkBuddy/5.13.4 WorkBuddy/5.13.4 CLI/2.185.0"; got != want {
		t.Fatalf("intl desktop UA = %q, want %q", got, want)
	}
	if got, want := desktopUA("cn"), "WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0"; got != want {
		t.Fatalf("cn desktop UA = %q, want %q", got, want)
	}
	if got, want := cliUA(), "CLI/2.192.0 CodeBuddy/2.192.0"; got != want {
		t.Fatalf("cli UA = %q, want %q", got, want)
	}
	if got, want := vscodeUA(), "VSCode/1.151.1 CodeBuddy/5.1.46889733"; got != want {
		t.Fatalf("vscode UA = %q, want %q", got, want)
	}

	t.Setenv("WB_DESKTOP_CHAT_COMPAT", "1")
	headers := buildIdentityHeaders(IdentityOptions{
		Realm: "cn", Product: "workbuddy", UID: "u-1", Token: "bearer-token",
	})
	if headers.Get("X-Auth-Method") != "bearer" || headers.Get("X-Feature-Module") != "chat" ||
		headers.Get("X-Agent-Runtime") != "local-agent" || headers.Get("X-Agent-Core") != "agent-cli" {
		t.Fatalf("desktop compat headers missing: %v", headers)
	}
	userinfo, err := base64.StdEncoding.DecodeString(headers.Get("X-Userinfo"))
	if err != nil {
		t.Fatalf("X-Userinfo decode: %v", err)
	}
	var info map[string]any
	if err := json.Unmarshal(userinfo, &info); err != nil || info["uin"] != "u-1" || info["token_source"] != "bearer" {
		t.Fatalf("X-Userinfo = %s (%v)", userinfo, err)
	}
	apiHeaders := buildIdentityHeaders(IdentityOptions{
		Realm: "cn", Product: "workbuddy", UID: "u-1", Token: "ck_static",
	})
	if apiHeaders.Get("X-Auth-Method") != "api_key" || apiHeaders.Get("X-Userinfo") != "" {
		t.Fatalf("api key desktop headers = %v", apiHeaders)
	}

	cliHeaders := buildIdentityHeaders(IdentityOptions{
		Realm: "cn", Product: "cli", UID: "u-1", Token: "t", DeviceToken: "cli-device-token",
	})
	if cliHeaders.Get("X-Device-Token") != "cli-device-token" {
		t.Fatalf("CLI X-Device-Token = %q", cliHeaders.Get("X-Device-Token"))
	}

	body := map[string]any{
		"model":            "deepseek-v4.1-flash",
		"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
		"reasoning_effort": "high",
	}
	out, err := chatBodyForProduct(body, productDesktop, Versions{})
	if err != nil {
		t.Fatalf("chatBodyForProduct desktop: %v", err)
	}
	if out["cache_retention"] != "long" || out["reasoning_summary"] != "auto" {
		t.Fatalf("desktop 5.13 extras = %#v", out)
	}
	extra, ok := out["extra_vars"].(map[string]any)
	if !ok || extra["initiator"] != "user" || extra["interactionType"] != "chat" {
		t.Fatalf("desktop extra_vars = %#v", out["extra_vars"])
	}
	var harness map[string]any
	if err := json.Unmarshal([]byte(extra["harnessMetadata"].(string)), &harness); err != nil {
		t.Fatalf("harnessMetadata: %v", err)
	}
	if harness["harnessVersion"] != "2.185.0" || harness["contextWindowId"] == "" {
		t.Fatalf("desktop harnessMetadata = %#v", harness)
	}
}

func TestTokenUncertainRefreshBlocksReplayAcrossRestart(t *testing.T) {
	now := fixedTokenNow()
	fake := &tokenTestFake{status: http.StatusInternalServerError, body: `{"msg":"upstream lost response"}`}
	provider, pool, dir, _ := newTokenTestProvider(t, realmIntl, now, fake,
		tokenTestAccountSpec{UID: "uncertain", Fields: map[string]any{
			"refreshToken": "once-refresh",
			"expiresAt":    now.Add(time.Hour).Unix(),
		}},
	)
	account := pool.Get("uncertain")
	if err := provider.ForceRefresh(context.Background(), account); err != nil {
		t.Fatalf("ForceRefresh with valid access token: %v", err)
	}
	if calls := len(fake.snapshot()); calls != 1 {
		t.Fatalf("first refresh calls = %d, want 1", calls)
	}
	account.mu.RLock()
	digest := account.Auth.UncertainRefreshDigest
	account.mu.RUnlock()
	if digest == "" {
		t.Fatal("uncertain refresh did not persist a digest marker")
	}
	if err := provider.ForceRefresh(context.Background(), account); err != nil {
		t.Fatalf("second ForceRefresh while valid: %v", err)
	}
	if calls := len(fake.snapshot()); calls != 1 {
		t.Fatalf("uncertain refresh replayed: calls = %d, want 1", calls)
	}

	reloadedProvider, reloadedPool := newPoolProvider(t, realmIntl, dir)
	reloadedProvider.tokenBaseURL = provider.tokenBaseURL
	reloadedProvider.tokenNow = func() time.Time { return now }
	reloaded := reloadedPool.Get("uncertain")
	if reloaded == nil || reloaded.Auth.UncertainRefreshDigest != digest {
		t.Fatalf("reloaded uncertain marker = %+v", reloaded)
	}
	if err := reloadedProvider.ForceRefresh(context.Background(), reloaded); err != nil {
		t.Fatalf("ForceRefresh after restart: %v", err)
	}
	if calls := len(fake.snapshot()); calls != 1 {
		t.Fatalf("uncertain refresh replayed after restart: calls = %d, want 1", calls)
	}

	fake.mu.Lock()
	fake.status = http.StatusOK
	fake.body = tokenSuccessBody("fresh-access", "fresh-refresh", now.Add(2*time.Hour))
	fake.mu.Unlock()
	reloaded.mu.Lock()
	reloaded.Auth.RefreshToken = "new-login-refresh"
	reloaded.mu.Unlock()
	if err := reloadedProvider.ForceRefresh(context.Background(), reloaded); err != nil {
		t.Fatalf("ForceRefresh with new refresh token: %v", err)
	}
	reloaded.mu.RLock()
	afterDigest := reloaded.Auth.UncertainRefreshDigest
	reloaded.mu.RUnlock()
	if afterDigest != "" {
		t.Fatalf("successful refresh did not clear uncertain marker: %q", afterDigest)
	}
	if calls := len(fake.snapshot()); calls != 2 {
		t.Fatalf("new refresh token calls = %d, want 2", calls)
	}
}
