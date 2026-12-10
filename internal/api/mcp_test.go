package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/keys"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/media"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/settings"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/usage"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func newMCPFixture(t *testing.T, enabled bool) *mediaFixture {
	t.Helper()
	cfg := media.DefaultConfig()
	cfg.Enabled = true
	cfg.StripWatermark = true
	fixture := newMediaFixture(t, cfg, nil)
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := store.Merge(map[string]any{"mcp_enabled": enabled}); err != nil {
		t.Fatal(err)
	}
	fixture.Server.settings = settings.New(settings.Service{Store: store, AccountsDir: dir})
	return fixture
}

func mcpCall(t *testing.T, fixture *mediaFixture, body string) map[string]any {
	t.Helper()
	rec := doRequest(fixture.Server, http.MethodPost, "/mcp", body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	return decodeBody(t, rec)
}

func TestMCPInitializeAndTools(t *testing.T) {
	fixture := newMCPFixture(t, true)
	body := mcpCall(t, fixture, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	result := body["result"].(map[string]any)
	if result["protocolVersion"] != mcpProtocolVersion {
		t.Fatalf("protocol = %#v", result)
	}
	caps := result["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Fatalf("capabilities = %#v", caps)
	}

	body = mcpCall(t, fixture, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := body["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 8 {
		t.Fatalf("tools = %d, want 8", len(tools))
	}
	names := map[string]bool{}
	for _, item := range tools {
		names[item.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{"list_media_models", "generate_image", "edit_image", "generate_video", "get_video", "strip_watermark", "get_credit_balance", "get_model_remaining"} {
		if !names[want] {
			t.Fatalf("missing tool %s in %#v", want, names)
		}
	}
}

func TestMCPNotificationsAndErrors(t *testing.T) {
	fixture := newMCPFixture(t, true)
	rec := doRequest(fixture.Server, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil)
	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("notification = %d %q", rec.Code, rec.Body.String())
	}
	body := mcpCall(t, fixture, `{"jsonrpc":"2.0","id":3,"method":"unknown"}`)
	errBody := body["error"].(map[string]any)
	if fmt.Sprint(errBody["code"]) != "-32601" {
		t.Fatalf("error = %#v", errBody)
	}
	rec = doRequest(fixture.Server, http.MethodPost, "/mcp", `{`, nil)
	body = decodeBody(t, rec)
	if fmt.Sprint(body["error"].(map[string]any)["code"]) != "-32700" {
		t.Fatalf("parse error = %#v", body)
	}
}

func TestMCPDisabled(t *testing.T) {
	fixture := newMCPFixture(t, false)
	rec := doRequest(fixture.Server, http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled = %d body=%s", rec.Code, rec.Body)
	}
}

func TestMCPStripWatermarkTool(t *testing.T) {
	fixture := newMCPFixture(t, true)
	data := watermarkTestPNG(t, 12, 20, 6)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{
			"name": "strip_watermark",
			"arguments": map[string]any{
				"image": "data:image/png;base64," + base64.StdEncoding.EncodeToString(data),
			},
		},
	})
	body := mcpCall(t, fixture, string(payload))
	result := body["result"].(map[string]any)
	if result["isError"] == true {
		t.Fatalf("tool error = %#v", result)
	}
	content := result["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content = %#v", content)
	}
	image := content[1].(map[string]any)
	if image["type"] != "image" || image["mimeType"] != "image/png" {
		t.Fatalf("image content = %#v", image)
	}
	encoded, _ := image["data"].(string)
	if _, err := base64.StdEncoding.DecodeString(encoded); err != nil {
		t.Fatalf("image data: %v", err)
	}
	text := content[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"cropped_rows":6`) {
		t.Fatalf("metadata = %s", text)
	}
}

func TestMCPToolErrorAndMethod(t *testing.T) {
	fixture := newMCPFixture(t, true)
	body := mcpCall(t, fixture, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"get_video","arguments":{}}}`)
	result := body["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("missing id should be a tool error: %#v", result)
	}
	rec := doRequest(fixture.Server, http.MethodGet, "/mcp", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d", rec.Code)
	}
}

func TestMCPListMediaModelsTool(t *testing.T) {
	fixture := newMCPFixture(t, true)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "tools/call",
		"params": map[string]any{"name": "list_media_models", "arguments": map[string]any{"realm": "cn"}},
	})
	body := mcpCall(t, fixture, string(payload))
	result := body["result"].(map[string]any)
	if result["isError"] == true {
		t.Fatalf("tool error = %#v", result)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "img-1") {
		t.Fatalf("models text = %s", text)
	}
}

func TestMCPGenerateImageTool(t *testing.T) {
	fixture := newMCPFixture(t, true)
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{
			"name":      "generate_image",
			"arguments": map[string]any{"prompt": "a cat", "model": "img-1", "size": "1024x1024"},
		},
	})
	body := mcpCall(t, fixture, string(payload))
	result := body["result"].(map[string]any)
	if result["isError"] == true {
		t.Fatalf("tool error = %#v", result)
	}
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "cdn.example/image.png") {
		t.Fatalf("image result = %s", text)
	}
	if fixture.Provider.imageCalls != 1 {
		t.Fatalf("provider image calls = %d", fixture.Provider.imageCalls)
	}
}

// mcpPreflightCreditSource exposes a local credit snapshot to the preflight
// tool. It intentionally has no media methods: calling it must never reach an
// upstream path.
type mcpPreflightCreditSource struct {
	*stubProvider

	mu            sync.Mutex
	rows          []providers.NotificationAccount
	err           error
	calls         int
	modelsCalls   int
	openCalls     int
	overviewCalls int
}

func (p *mcpPreflightCreditSource) NotificationAccounts(ctx context.Context) ([]providers.NotificationAccount, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return append([]providers.NotificationAccount(nil), p.rows...), p.err
}

// The explicit wrappers shadow the embedded stub methods so the no-upstream
// test can prove the preflight path never calls them.
func (p *mcpPreflightCreditSource) Models(ctx context.Context, force bool) ([]providers.Model, error) {
	p.mu.Lock()
	p.modelsCalls++
	p.mu.Unlock()
	return p.stubProvider.Models(ctx, force)
}

func (p *mcpPreflightCreditSource) OpenChat(ctx context.Context, req providers.ChatRequest) (providers.ChatStream, error) {
	p.mu.Lock()
	p.openCalls++
	p.mu.Unlock()
	return p.stubProvider.OpenChat(ctx, req)
}

func (p *mcpPreflightCreditSource) Overview(ctx context.Context, force bool) (any, error) {
	p.mu.Lock()
	p.overviewCalls++
	p.mu.Unlock()
	return p.stubProvider.Overview(ctx, force)
}

func (p *mcpPreflightCreditSource) snapshotCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *mcpPreflightCreditSource) providerCalls() (models, open, overview int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.modelsCalls, p.openCalls, p.overviewCalls
}

func newMCPPreflightFixture(t *testing.T) (*mediaFixture, *mcpPreflightCreditSource, *usage.Service) {
	t.Helper()
	fixture := newMCPFixture(t, true)
	source := &mcpPreflightCreditSource{stubProvider: &stubProvider{id: "credit", realm: "cn"}}
	fixture.Server.providers = []providers.Provider{source}

	now := time.Date(2026, 1, 5, 12, 0, 0, 0, time.Local)
	nowEpoch := float64(now.Unix())
	paths := usage.Paths{
		Dir:           fixture.Dir,
		Log:           fixture.UsageLog,
		LimitEvents:   filepath.Join(fixture.Dir, "limit-events.jsonl"),
		EstimateDaily: filepath.Join(fixture.Dir, "estimate-daily.json"),
	}
	service := usage.NewService(usage.New(paths), nil, nil)
	service.Now = func() time.Time { return now }
	service.DefaultRealm = "intl"
	service.RemainingAccounts = []usage.RemainingAccount{
		{UID: "u1", Nickname: "13812345678", Realm: "intl", Enabled: true},
		{UID: "u2", Nickname: "alt-acc", Realm: "intl", Enabled: true},
		{UID: "u3", Nickname: "cn-acc", Realm: "cn", Enabled: true},
		{UID: "u4", Nickname: "other-acc", Realm: "codearts", Enabled: true},
	}
	events := []map[string]any{
		{"at": nowEpoch, "reset": nowEpoch - 3600, "uid": "u1", "model": "deepseek-v4.1-flash", "realm": "intl", "sample": 1000},
		{"at": nowEpoch, "reset": nowEpoch - 3600, "uid": "u2", "model": "deepseek-v4.1-flash", "realm": "intl", "sample": 1000},
		{"at": nowEpoch, "reset": nowEpoch - 3600, "uid": "u3", "model": "glm-5.3-flash", "realm": "cn", "sample": 500},
		{"at": nowEpoch, "reset": nowEpoch - 3600, "uid": "u4", "model": "other-model", "realm": "codearts", "sample": 200},
	}
	var buffer bytes.Buffer
	for _, event := range events {
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		buffer.Write(encoded)
		buffer.WriteByte('\n')
	}
	if err := os.WriteFile(paths.LimitEvents, buffer.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.Server.usage = service
	return fixture, source, service
}

func mcpPreflightTool(t *testing.T, fixture *mediaFixture, entry *keys.Entry, name string, args map[string]any) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	if entry != nil {
		req = req.WithContext(context.WithValue(req.Context(), keyEntryContextKey{}, entry))
	}
	return fixture.Server.mcpCallTool(req.Context(), req, name, args)
}

func mcpToolPayload(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	if result["isError"] == true {
		t.Fatalf("tool error = %#v", result)
	}
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("content = %#v", result)
	}
	text, ok := content[0].(map[string]any)["text"].(string)
	if !ok {
		t.Fatalf("text content = %#v", content[0])
	}
	var payload map[string]any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&payload); err != nil {
		t.Fatalf("decode tool payload %q: %v", text, err)
	}
	return payload
}

func mcpToolIsError(result map[string]any) bool {
	return result["isError"] == true
}

func mcpFloat(t *testing.T, value any) float64 {
	t.Helper()
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Float64()
		if err != nil {
			t.Fatalf("number %q: %v", typed, err)
		}
		return number
	case float64:
		return typed
	case int64:
		return float64(typed)
	case int:
		return float64(typed)
	default:
		t.Fatalf("not a number: %#v", value)
		return 0
	}
}

func mcpBreakdownEntry(t *testing.T, breakdown []any, realm string) map[string]any {
	t.Helper()
	for _, item := range breakdown {
		entry, ok := item.(map[string]any)
		if ok && entry["realm"] == realm {
			return entry
		}
	}
	t.Fatalf("breakdown realm %s missing in %#v", realm, breakdown)
	return nil
}

func mcpFindRow(t *testing.T, rows any, uid string) map[string]any {
	t.Helper()
	var typed []map[string]any
	switch value := rows.(type) {
	case []map[string]any:
		typed = value
	case []any:
		for _, item := range value {
			if row, ok := item.(map[string]any); ok {
				typed = append(typed, row)
			}
		}
	}
	for _, row := range typed {
		if row["uid"] == uid {
			return row
		}
	}
	t.Fatalf("row %s missing in %#v", uid, rows)
	return nil
}

func TestMCPPreflightToolList(t *testing.T) {
	fixture := newMCPFixture(t, true)
	body := mcpCall(t, fixture, `{"jsonrpc":"2.0","id":8,"method":"tools/list"}`)
	tools := body["result"].(map[string]any)["tools"].([]any)
	names := map[string]map[string]any{}
	for _, item := range tools {
		tool := item.(map[string]any)
		names[tool["name"].(string)] = tool
	}
	for _, want := range []string{"get_credit_balance", "get_model_remaining"} {
		if names[want] == nil {
			t.Fatalf("missing preflight tool %s", want)
		}
	}
	schema := names["get_credit_balance"]["inputSchema"].(map[string]any)
	properties := schema["properties"].(map[string]any)
	realm := properties["realm"].(map[string]any)
	enum := realm["enum"].([]any)
	seen := map[string]bool{}
	for _, value := range enum {
		seen[value.(string)] = true
	}
	for _, want := range []string{"cn", "intl", "codearts", "raccoon", "all"} {
		if !seen[want] {
			t.Fatalf("credit realm enum missing %s: %#v", want, enum)
		}
	}
}

func TestMCPPreflightCreditBalance(t *testing.T) {
	fixture, source, _ := newMCPPreflightFixture(t)
	source.rows = []providers.NotificationAccount{
		{UID: "u1", Nickname: "one", Realm: "intl", CreditsRemain: 120.5, CreditsTotal: 200},
		{UID: "u2", Nickname: "two", Realm: "intl"},
		{UID: "u3", Nickname: "three", Realm: "cn", CreditsRemain: 50, CreditsTotal: 100},
		{UID: "u4", Nickname: "four", Realm: "intl", Disabled: true, CreditsRemain: 999, CreditsTotal: 1000},
	}

	payload := mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_credit_balance", map[string]any{"realm": "intl"}))
	if mcpFloat(t, payload["balance"]) != 120.5 || payload["unit"] != "credit" || payload["realm"] != "intl" {
		t.Fatalf("intl balance = %#v", payload)
	}
	if mcpFloat(t, payload["accounts_enabled"]) != 2 || mcpFloat(t, payload["accounts_with_credit_data"]) != 1 {
		t.Fatalf("intl counts = %#v", payload)
	}

	// An account without a snapshot keeps balance null instead of reporting 0.
	payload = mcpToolPayload(t, mcpPreflightTool(t, fixture, &keys.Entry{Accounts: []string{"u2"}}, "get_credit_balance", map[string]any{"realm": "intl"}))
	if payload["balance"] != nil || mcpFloat(t, payload["accounts_enabled"]) != 1 || mcpFloat(t, payload["accounts_with_credit_data"]) != 0 {
		t.Fatalf("unknown balance = %#v", payload)
	}

	payload = mcpToolPayload(t, mcpPreflightTool(t, fixture, &keys.Entry{Accounts: []string{"u1"}}, "get_credit_balance", map[string]any{"realm": "intl"}))
	if mcpFloat(t, payload["balance"]) != 120.5 || mcpFloat(t, payload["accounts_enabled"]) != 1 {
		t.Fatalf("allow-listed balance = %#v", payload)
	}

	payload = mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_credit_balance", map[string]any{"realm": "cn"}))
	if mcpFloat(t, payload["balance"]) != 50 || payload["realm"] != "cn" {
		t.Fatalf("cn balance = %#v", payload)
	}

	// A realm-bound key cannot query another exit, but an omitted realm follows
	// the binding.
	if result := mcpPreflightTool(t, fixture, &keys.Entry{Realm: "cn"}, "get_credit_balance", map[string]any{"realm": "intl"}); !mcpToolIsError(result) {
		t.Fatalf("cross-realm should fail: %#v", result)
	}
	payload = mcpToolPayload(t, mcpPreflightTool(t, fixture, &keys.Entry{Realm: "cn"}, "get_credit_balance", nil))
	if payload["realm"] != "cn" || mcpFloat(t, payload["balance"]) != 50 {
		t.Fatalf("bound realm balance = %#v", payload)
	}
	payload = mcpToolPayload(t, mcpPreflightTool(t, fixture, &keys.Entry{Realm: "gateway"}, "get_credit_balance", nil))
	if payload["realm"] != "all" || payload["balance"] != nil {
		t.Fatalf("gateway aggregate must be null: %#v", payload)
	}
	if mcpFloat(t, payload["accounts_enabled"]) != 3 || mcpFloat(t, payload["accounts_with_credit_data"]) != 2 {
		t.Fatalf("gateway counts = %#v", payload)
	}
	breakdown := payload["breakdown"].([]any)
	if len(breakdown) != 2 {
		t.Fatalf("gateway breakdown = %#v", breakdown)
	}
	intlEntry := mcpBreakdownEntry(t, breakdown, "intl")
	if intlEntry["provider"] != "credit" || mcpFloat(t, intlEntry["balance"]) != 120.5 || mcpFloat(t, intlEntry["accounts_enabled"]) != 2 {
		t.Fatalf("intl breakdown = %#v", intlEntry)
	}
	cnEntry := mcpBreakdownEntry(t, breakdown, "cn")
	if mcpFloat(t, cnEntry["balance"]) != 50 || mcpFloat(t, cnEntry["accounts_enabled"]) != 1 {
		t.Fatalf("cn breakdown = %#v", cnEntry)
	}

	if result := mcpPreflightTool(t, fixture, nil, "get_credit_balance", map[string]any{"realm": "mars"}); !mcpToolIsError(result) {
		t.Fatalf("invalid realm should fail: %#v", result)
	}
}

func TestMCPPreflightCreditBalanceBreakdownByProvider(t *testing.T) {
	fixture, source, _ := newMCPPreflightFixture(t)
	source.rows = []providers.NotificationAccount{
		{UID: "u1", Realm: "intl", CreditsRemain: 120.5, CreditsTotal: 200},
	}
	second := &mcpPreflightCreditSource{stubProvider: &stubProvider{id: "codearts", realm: "codearts"}}
	second.rows = []providers.NotificationAccount{
		{UID: "c1", Realm: "codearts", CreditsRemain: 7, CreditsTotal: 10},
	}
	fixture.Server.providers = append(fixture.Server.providers, second)

	payload := mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_credit_balance", map[string]any{"realm": "all"}))
	if payload["balance"] != nil || payload["realm"] != "all" || payload["unit"] != "credit" {
		t.Fatalf("all-provider aggregate = %#v", payload)
	}
	if mcpFloat(t, payload["accounts_enabled"]) != 2 || mcpFloat(t, payload["accounts_with_credit_data"]) != 2 {
		t.Fatalf("all-provider counts = %#v", payload)
	}
	breakdown := payload["breakdown"].([]any)
	if len(breakdown) != 2 {
		t.Fatalf("breakdown = %#v", breakdown)
	}
	intlEntry := mcpBreakdownEntry(t, breakdown, "intl")
	if intlEntry["provider"] != "credit" || mcpFloat(t, intlEntry["balance"]) != 120.5 || intlEntry["unit"] != "credit" {
		t.Fatalf("intl provider breakdown = %#v", intlEntry)
	}
	codeartsEntry := mcpBreakdownEntry(t, breakdown, "codearts")
	if codeartsEntry["provider"] != "codearts" || mcpFloat(t, codeartsEntry["balance"]) != 7 || codeartsEntry["unit"] != "credit" {
		t.Fatalf("codearts provider breakdown = %#v", codeartsEntry)
	}

	// Single-realm calls keep the original aggregate shape without a breakdown.
	single := mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_credit_balance", map[string]any{"realm": "codearts"}))
	if mcpFloat(t, single["balance"]) != 7 || single["breakdown"] != nil {
		t.Fatalf("single realm changed shape = %#v", single)
	}
}

func TestMCPPreflightModelRemaining(t *testing.T) {
	fixture, _, service := newMCPPreflightFixture(t)

	payload := mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_model_remaining", map[string]any{"model": "DeepSeek-V4.1", "realm": "all"}))
	if payload["realm"] != "all" || payload["model_filter"] != "deepseek-v4.1" {
		t.Fatalf("filter echo = %#v", payload)
	}
	rows := payload["rows"].([]any)
	if len(rows) != 2 {
		t.Fatalf("rows = %#v", rows)
	}
	models := payload["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models = %#v", models)
	}
	model := models[0].(map[string]any)
	if mcpFloat(t, model["total_remaining"]) != 2000 || mcpFloat(t, model["pairs"]) != 2 || mcpFloat(t, model["available"]) != 2 {
		t.Fatalf("re-aggregated model = %#v", model)
	}
	// Phone-number nicknames are masked, other names are untouched.
	if got := mcpFindRow(t, rows, "u1")["nickname"]; got != "138****5678" {
		t.Fatalf("u1 nickname = %#v", got)
	}
	if got := mcpFindRow(t, rows, "u2")["nickname"]; got != "alt-acc" {
		t.Fatalf("u2 nickname = %#v", got)
	}
	// Redaction is copy-on-write: the cached estimate keeps the real nickname.
	cached, err := service.Remaining(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := mcpFindRow(t, cached["rows"].([]map[string]any), "u1")["nickname"]; got != "13812345678" {
		t.Fatalf("cached nickname mutated: %#v", got)
	}

	payload = mcpToolPayload(t, mcpPreflightTool(t, fixture, &keys.Entry{Accounts: []string{"u1"}}, "get_model_remaining", map[string]any{"model": "deepseek", "realm": "all"}))
	rows = payload["rows"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["uid"] != "u1" {
		t.Fatalf("allow-listed rows = %#v", rows)
	}
	model = payload["models"].([]any)[0].(map[string]any)
	if mcpFloat(t, model["total_remaining"]) != 1000 || mcpFloat(t, model["pairs"]) != 1 {
		t.Fatalf("allow-listed aggregate = %#v", model)
	}

	payload = mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_model_remaining", map[string]any{"realm": "cn"}))
	rows = payload["rows"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["model"] != "glm-5.3-flash" {
		t.Fatalf("cn rows = %#v", rows)
	}

	payload = mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_model_remaining", map[string]any{"model": "zzz", "realm": "all"}))
	if len(payload["rows"].([]any)) != 0 || len(payload["models"].([]any)) != 0 || payload["model_filter"] != "zzz" {
		t.Fatalf("empty filter = %#v", payload)
	}

	payload = mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_model_remaining", nil))
	if payload["realm"] != "intl" {
		t.Fatalf("default realm = %#v", payload)
	}

	if result := mcpPreflightTool(t, fixture, nil, "get_model_remaining", map[string]any{"model": 123}); !mcpToolIsError(result) {
		t.Fatalf("non-string model should fail: %#v", result)
	}
	if result := mcpPreflightTool(t, fixture, &keys.Entry{Realm: "cn"}, "get_model_remaining", map[string]any{"realm": "intl"}); !mcpToolIsError(result) {
		t.Fatalf("cross-realm remaining should fail: %#v", result)
	}
	if result := mcpPreflightTool(t, fixture, nil, "get_model_remaining", map[string]any{"realm": "mars"}); !mcpToolIsError(result) {
		t.Fatalf("invalid remaining realm should fail: %#v", result)
	}
}

func readOptionalFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	return data
}

func TestMCPPreflightNoUpstreamOrUsageRow(t *testing.T) {
	fixture, source, _ := newMCPPreflightFixture(t)
	source.rows = []providers.NotificationAccount{
		{UID: "u1", Nickname: "one", Realm: "intl", CreditsRemain: 10, CreditsTotal: 20},
	}
	before := readOptionalFile(t, fixture.UsageLog)

	_ = mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_credit_balance", map[string]any{"realm": "intl"}))
	_ = mcpToolPayload(t, mcpPreflightTool(t, fixture, nil, "get_model_remaining", map[string]any{"realm": "intl"}))

	after := readOptionalFile(t, fixture.UsageLog)
	if !bytes.Equal(before, after) {
		t.Fatalf("preflight wrote a usage row: before=%q after=%q", before, after)
	}
	fixture.Provider.mu.Lock()
	imageCalls, modelCalls, submitCalls, pollCalls := fixture.Provider.imageCalls, fixture.Provider.modelCalls, fixture.Provider.submitCalls, fixture.Provider.pollCalls
	fixture.Provider.mu.Unlock()
	if imageCalls != 0 || modelCalls != 0 || submitCalls != 0 || pollCalls != 0 {
		t.Fatalf("preflight reached media upstream: image=%d model=%d submit=%d poll=%d", imageCalls, modelCalls, submitCalls, pollCalls)
	}
	modelsCalls, openCalls, overviewCalls := source.providerCalls()
	if modelsCalls != 0 || openCalls != 0 || overviewCalls != 0 {
		t.Fatalf("preflight reached provider methods: models=%d open=%d overview=%d", modelsCalls, openCalls, overviewCalls)
	}
	if source.snapshotCalls() != 1 {
		t.Fatalf("credit snapshot calls = %d", source.snapshotCalls())
	}
}
