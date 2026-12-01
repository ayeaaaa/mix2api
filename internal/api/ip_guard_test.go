package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/platform/settings"
)

func TestRequestClientIPTrustedProxy(t *testing.T) {
	trusted := []string{"10.0.0.0/8"}
	cases := []struct {
		name      string
		remote    string
		realIP    string
		forwarded string
		want      string
	}{
		{name: "direct peer", remote: "203.0.113.9:1234", realIP: "198.51.100.7", want: "203.0.113.9"},
		{name: "loopback proxy real-ip", remote: "127.0.0.1:1234", realIP: "198.51.100.7", want: "198.51.100.7"},
		{name: "trusted proxy xff", remote: "10.1.2.3:1234", forwarded: "198.51.100.7, 10.1.2.3", want: "198.51.100.7"},
		{name: "trusted proxy xff ignores spoofed left", remote: "10.1.2.3:1234", forwarded: "198.51.100.7, 203.0.113.9", want: "203.0.113.9"},
		{name: "trusted proxy xff with port", remote: "10.1.2.3:1234", forwarded: "198.51.100.7:5555", want: "198.51.100.7"},
		{name: "untrusted proxy ignores xff", remote: "203.0.113.9:1234", forwarded: "198.51.100.7", want: "203.0.113.9"},
		{name: "bad remote", remote: "not-an-ip", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			r.RemoteAddr = tc.remote
			if tc.realIP != "" {
				r.Header.Set("X-Real-IP", tc.realIP)
			}
			if tc.forwarded != "" {
				r.Header.Set("X-Forwarded-For", tc.forwarded)
			}
			got := requestClientIP(r, trusted)
			if tc.want == "" {
				if got != nil {
					t.Fatalf("requestClientIP = %v, want nil", got)
				}
				return
			}
			if got == nil || got.String() != tc.want {
				t.Fatalf("requestClientIP = %v, want %s", got, tc.want)
			}
		})
	}
}

func TestIPGuardBlocksAndExempts(t *testing.T) {
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	if _, err := store.Merge(map[string]any{
		"ip_blacklist":    []any{"203.0.113.0/24"},
		"trusted_proxies": []any{"10.0.0.0/8"},
	}); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	service := settings.New(settings.Service{Store: store, AccountsDir: dir})
	server := &Server{settings: service}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })

	request := func(path, remote, realIP string) int {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = remote
		if realIP != "" {
			r.Header.Set("X-Real-IP", realIP)
		}
		rec := httptest.NewRecorder()
		server.ipGuard(next).ServeHTTP(rec, r)
		return rec.Code
	}
	if got := request("/v1/models", "203.0.113.9:1234", ""); got != http.StatusForbidden {
		t.Fatalf("blacklisted direct = %d, want 403", got)
	}
	if got := request("/v1/models", "127.0.0.1:1234", "203.0.113.9"); got != http.StatusForbidden {
		t.Fatalf("blacklisted forwarded = %d, want 403", got)
	}
	if got := request("/health", "203.0.113.9:1234", ""); got != http.StatusOK {
		t.Fatalf("health exempt = %d, want 200", got)
	}
	if got := request("/panel/", "203.0.113.9:1234", ""); got != http.StatusOK {
		t.Fatalf("panel exempt = %d, want 200", got)
	}
	if got := request("/v1/models", "198.51.100.9:1234", ""); got != http.StatusOK {
		t.Fatalf("allowed = %d, want 200", got)
	}
}
