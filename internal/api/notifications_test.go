package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/platform/notify"
	panelplatform "github.com/ayeaaaa/mix2api-v2/internal/platform/panel"
)

func notificationTestServer(t *testing.T, service *notify.Service) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	if service == nil {
		service = notify.NewService(notify.Options{AccountsDir: dir})
	}
	sessions := panelplatform.NewSessions(time.Hour)
	token := sessions.Create()
	server := New(ServerOptions{
		Platform:      &PlatformServices{Notifications: service},
		PanelSessions: sessions,
	})
	return server, token
}

func notificationService(t *testing.T) (*notify.Service, string) {
	t.Helper()
	dir := t.TempDir()
	return notify.NewService(notify.Options{AccountsDir: dir}), dir
}

func TestNotificationAPIAuthGate(t *testing.T) {
	service, _ := notificationService(t)
	server, _ := notificationTestServer(t, service)

	targets := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/notifications/settings"},
		{http.MethodPost, "/notifications/save"},
		{http.MethodPost, "/notifications/test"},
		{http.MethodGet, "/notifications/status"},
		{http.MethodGet, "/notifications/not-a-route"},
	}
	for _, target := range targets {
		rec := doRequest(server, target.method, target.path, `{}`, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s = %d body=%s", target.method, target.path, rec.Code, rec.Body)
		}
		body := decodeBody(t, rec)
		envelope, ok := body["error"].(map[string]any)
		if !ok || envelope["type"] != "invalid_request_error" {
			t.Fatalf("%s %s missing auth envelope: %s", target.method, target.path, rec.Body)
		}
		if envelope["message"] != "panel password required" {
			t.Fatalf("%s %s auth message = %v", target.method, target.path, envelope["message"])
		}
	}
}

func TestNotificationSettingsAPI(t *testing.T) {
	service, dir := notificationService(t)
	server, token := notificationTestServer(t, service)
	headers := map[string]string{"X-Panel-Token": token}

	rec := doRequest(server, http.MethodGet, "/notifications/settings", "", headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings status = %d body=%s", rec.Code, rec.Body)
	}
	view := decodeBody(t, rec)
	if view["enabled"] != false {
		t.Fatalf("default enabled = %#v", view["enabled"])
	}
	if node, _ := view["node_name"].(string); strings.TrimSpace(node) == "" {
		t.Fatalf("default node_name is empty: %#v", view)
	}
	channels, _ := view["channels"].(map[string]any)
	email, _ := channels["email"].(map[string]any)
	if email["port"] != json.Number("587") {
		t.Fatalf("default email port = %#v", email["port"])
	}
	events, _ := view["events"].(map[string]any)
	offline, _ := events["account_offline"].(map[string]any)
	if offline["enabled"] != true {
		t.Fatalf("default account_offline = %#v", offline)
	}

	// A real receiver proves POST /notifications/test delivers through the
	// saved configuration instead of an unsaved form body.
	var hits atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	rec = doRequest(server, http.MethodPost, "/notifications/save", `{
		"enabled": true,
		"node_name": "node-a",
		"channels": {
			"telegram": {"enabled": true, "token": "tg-secret-token", "chat_id": "42"},
			"webhook": {"enabled": true, "url": "`+receiver.URL+`/hook-secret-path", "secret": "hmac-secret"}
		}
	}`, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("save status = %d body=%s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, secret := range []string{"tg-secret-token", "hmac-secret", "hook-secret-path"} {
		if strings.Contains(body, secret) {
			t.Fatalf("save response leaked %q: %s", secret, body)
		}
	}
	reply := decodeBody(t, rec)
	repliedChannels, _ := reply["channels"].(map[string]any)
	telegram, _ := repliedChannels["telegram"].(map[string]any)
	if telegram["token_set"] != true || telegram["token_hint"] != "********" {
		t.Fatalf("telegram view = %#v", telegram)
	}
	webhook, _ := repliedChannels["webhook"].(map[string]any)
	if webhook["url_set"] != true || strings.Contains(webhook["url_hint"].(string), "hook-secret-path") {
		t.Fatalf("webhook view = %#v", webhook)
	}

	rec = doRequest(server, http.MethodGet, "/notifications/settings", "", headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("settings after save = %d body=%s", rec.Code, rec.Body)
	}
	for _, secret := range []string{"tg-secret-token", "hmac-secret", "hook-secret-path"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("settings leaked %q: %s", secret, rec.Body)
		}
	}

	info, err := os.Stat(filepath.Join(dir, "notifications.json"))
	if err != nil {
		t.Fatalf("config stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %o, want 0600", info.Mode().Perm())
	}

	rec = doRequest(server, http.MethodPost, "/notifications/test", `{"channel":"webhook"}`, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("test status = %d body=%s", rec.Code, rec.Body)
	}
	if hits.Load() != 1 {
		t.Fatalf("receiver hits = %d, want 1", hits.Load())
	}
	if reply := decodeBody(t, rec); reply["ok"] != true {
		t.Fatalf("test reply = %#v", reply)
	}

	rec = doRequest(server, http.MethodGet, "/notifications/status", "", headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	status := decodeBody(t, rec)
	if status["enabled"] != true {
		t.Fatalf("runtime status = %#v", status)
	}
	if _, ok := status["last_deliveries"].([]any); !ok {
		t.Fatalf("last_deliveries = %#v", status["last_deliveries"])
	}

	rec = doRequest(server, http.MethodGet, "/notifications/save", "", headers)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET save = %d body=%s", rec.Code, rec.Body)
	}
	rec = doRequest(server, http.MethodPost, "/notifications/save", `{not-json`, headers)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid save body = %d body=%s", rec.Code, rec.Body)
	}
}
