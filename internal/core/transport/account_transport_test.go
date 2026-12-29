package transport

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAccountTransportPoolIsolation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.RemoteAddr)
	}))
	defer server.Close()

	client := NewClient(ClientOptions{})
	defer client.Close()

	call := func(uid string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(WithAccountUID(context.Background(), uid), req, "")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	a1 := call("acct-a")
	a2 := call("acct-a")
	b1 := call("acct-b")
	b2 := call("acct-b")
	if a1 == "" || a1 != a2 {
		t.Fatalf("account a did not reuse its keep-alive socket: %q / %q", a1, a2)
	}
	if b1 == "" || b1 != b2 {
		t.Fatalf("account b did not reuse its keep-alive socket: %q / %q", b1, b2)
	}
	if a1 == b1 {
		t.Fatalf("accounts shared one TCP connection: %q", a1)
	}

	client.DropAccountIdle("acct-a")
	if got := call("acct-b"); got != b1 {
		t.Fatalf("dropping acct-a disturbed acct-b: %q -> %q", b1, got)
	}
	if got := call("acct-a"); got == a1 {
		t.Fatalf("acct-a reused socket after DropAccountIdle: %q", got)
	}
}

func TestAccountTransportPoolLimitsAndLRU(t *testing.T) {
	client := NewClient(ClientOptions{})
	defer client.Close()

	first, err := client.accountTransportFor("u1", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.accountTransportFor("u2", "")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("distinct accounts shared a transport")
	}
	if first.MaxIdleConns != accountMaxIdleConns || first.MaxIdleConnsPerHost != accountMaxIdleConnsPerHost {
		t.Fatalf("idle limits = %d/%d, want %d/%d",
			first.MaxIdleConns, first.MaxIdleConnsPerHost, accountMaxIdleConns, accountMaxIdleConnsPerHost)
	}
	again, err := client.accountTransportFor("u1", "")
	if err != nil || again != first {
		t.Fatalf("account transport cache miss: %v", err)
	}
	for i := 0; i < accountTransportPoolMax-1; i++ {
		if _, err := client.accountTransportFor("extra-"+strings.Repeat("x", i%5)+string(rune('a'+i%26))+string(rune('0'+i/26)), ""); err != nil {
			t.Fatal(err)
		}
	}
	client.accountMu.Lock()
	count := len(client.accountEntries)
	_, hasU1 := client.accountEntries["u1\x00"]
	_, hasU2 := client.accountEntries["u2\x00"]
	client.accountMu.Unlock()
	if count != accountTransportPoolMax {
		t.Fatalf("account transport cache size = %d, want %d", count, accountTransportPoolMax)
	}
	if hasU2 {
		t.Fatal("LRU evicted recently used u1 before least-recently-used u2")
	}
	if !hasU1 {
		t.Fatal("LRU evicted recently used u1")
	}
}
