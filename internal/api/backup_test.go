package api

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/backup"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/settings"
)

func TestSettingsBackupAndRestoreHandlers(t *testing.T) {
	dir := t.TempDir()
	accounts := filepath.Join(dir, "accounts")
	usage := filepath.Join(dir, "usage")
	if err := os.MkdirAll(accounts, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(usage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accounts, "settings.json"), []byte(`{"panel_password":"hash"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(usage, "usage.jsonl"), []byte(`{"at":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := config.New(filepath.Join(accounts, "settings.json"))
	service := settings.New(settings.Service{Store: store, AccountsDir: accounts, UsageDir: usage})
	server := New(ServerOptions{Settings: service, PanelAuth: passThroughAuth, APIKeyAuth: passThroughAuth})

	rec := doRequest(server, http.MethodGet, "/settings/backup", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("backup status=%d body=%s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Content-Type") != "application/zip" || rec.Body.Len() < 4 || rec.Body.String()[:2] != "PK" {
		t.Fatalf("backup headers=%v body=%q", rec.Header(), rec.Body.String()[:min(8, rec.Body.Len())])
	}
	archive := rec.Body.Bytes()
	if _, err := backup.Validate(writeTempZip(t, archive)); err != nil {
		t.Fatalf("backup validation: %v", err)
	}

	rec = doRequest(server, http.MethodPost, "/settings/restore", string(archive), map[string]string{"Content-Type": "application/zip"})
	if rec.Code != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", rec.Code, rec.Body)
	}
	if body := decodeBody(t, rec); body["restart_required"] != true {
		t.Fatalf("restore body = %#v", body)
	}
	if _, err := os.Stat(filepath.Join(accounts, backup.PendingName)); err != nil {
		t.Fatalf("pending archive missing: %v", err)
	}

	rec = doRequest(server, http.MethodPost, "/settings/restore", "not a zip", map[string]string{"Content-Type": "application/zip"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid restore status=%d body=%s", rec.Code, rec.Body)
	}
}

func writeTempZip(t *testing.T, body []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.zip")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
