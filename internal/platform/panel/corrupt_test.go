package panel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
)

// TestSettingsCorruptPasswordFailsClosed covers the security half of the
// corruption guard: a broken settings.json must not make the panel advertise
// or accept the bootstrap "admin" password.
func TestSettingsCorruptPasswordFailsClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	broken := []byte(`{"panel_password_hash":"abc","broken":`)
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	store := config.New(path)
	password := NewPassword(store)

	if password.IsDefault() {
		t.Fatal("corrupt settings reported the default password")
	}
	valid, err := password.Verify("admin")
	if err == nil {
		t.Fatal("Verify(admin) over corrupt settings returned no error")
	}
	if valid {
		t.Fatal("corrupt settings accepted the bootstrap password")
	}
	if !strings.Contains(err.Error(), "解析失败") {
		t.Fatalf("Verify error = %v, want a parse-failure diagnostic", err)
	}

	// Repairing the file clears the fail-closed state and restores the normal
	// fresh-install behavior.
	if err := os.WriteFile(path, []byte(`{"panel_password_default":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !password.IsDefault() {
		t.Fatal("repaired settings did not report the default password")
	}
	valid, err = password.Verify("admin")
	if err != nil || !valid {
		t.Fatalf("Verify(admin) after repair = %v %v", valid, err)
	}
}
