package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/media"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/settings"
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
	if len(tools) != 6 {
		t.Fatalf("tools = %d, want 6", len(tools))
	}
	names := map[string]bool{}
	for _, item := range tools {
		names[item.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{"list_media_models", "generate_image", "edit_image", "generate_video", "get_video", "strip_watermark"} {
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
