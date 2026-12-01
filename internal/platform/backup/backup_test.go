package backup

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestCreateValidateAndRestore(t *testing.T) {
	root := t.TempDir()
	accounts := filepath.Join(root, "accounts")
	usage := filepath.Join(root, "usage")
	writeFile(t, filepath.Join(accounts, "settings.json"), `{"api_keys":[{"key":"secret"}]}`)
	writeFile(t, filepath.Join(accounts, "notifications.json"), `{"telegram":{"token":"secret"}}`)
	writeFile(t, filepath.Join(accounts, "account.json"), `{"uid":"u1"}`)
	writeFile(t, filepath.Join(usage, "usage.jsonl"), `{"at":1,"key":"k1"}`+"\n")
	writeFile(t, filepath.Join(accounts, PendingName), "stale")
	writeFile(t, filepath.Join(accounts, PreviousName), "stale-previous")

	archive, err := Create(accounts, usage)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(archive)
	if _, err := Validate(archive); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	reader, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, file := range reader.File {
		names[file.Name] = true
	}
	_ = reader.Close()
	for _, want := range []string{ManifestName, "accounts/settings.json", "accounts/notifications.json", "accounts/account.json", "usage/usage.jsonl"} {
		if !names[want] {
			t.Fatalf("missing %s in %#v", want, names)
		}
	}
	if names["accounts/"+PendingName] || names["accounts/"+PreviousName] {
		t.Fatalf("restore artifacts leaked into backup: %#v", names)
	}

	// Change the live tree, stage the archive, then apply it. The restored
	// tree must replace (not merge) the current data.
	writeFile(t, filepath.Join(accounts, "settings.json"), `{"changed":true}`)
	writeFile(t, filepath.Join(accounts, "new.json"), `{"new":true}`)
	if err := Stage(archive, accounts); err != nil {
		t.Fatal(err)
	}
	if err := ApplyPending(accounts, usage); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(accounts, "settings.json")); !strings.Contains(got, "secret") {
		t.Fatalf("settings not restored: %s", got)
	}
	if _, err := os.Stat(filepath.Join(accounts, "new.json")); !os.IsNotExist(err) {
		t.Fatalf("new file survived replacement: %v", err)
	}
	if got := readFile(t, filepath.Join(usage, "usage.jsonl")); !strings.Contains(got, `"k1"`) {
		t.Fatalf("usage not restored: %s", got)
	}
	if _, err := os.Stat(filepath.Join(accounts, PendingName)); !os.IsNotExist(err) {
		t.Fatalf("pending archive survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(accounts, PreviousName)); err != nil {
		t.Fatalf("previous snapshot missing: %v", err)
	}
}

func TestCopyLimitedRejectsOverflow(t *testing.T) {
	var out bytes.Buffer
	if n, err := copyLimited(&out, strings.NewReader("1234"), 4); err != nil || n != 4 {
		t.Fatalf("exact limit copy = %d/%v, want 4/nil", n, err)
	}
	out.Reset()
	if _, err := copyLimited(&out, strings.NewReader("12345"), 4); err == nil {
		t.Fatal("copy beyond the limit was accepted")
	}
}

func TestValidateRejectsUnsafeArchive(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "bad.zip")
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	manifest, _ := json.Marshal(Manifest{Format: Format, Version: Version})
	entry, _ := writer.Create(ManifestName)
	_, _ = entry.Write(manifest)
	entry, _ = writer.Create("accounts/settings.json")
	_, _ = entry.Write([]byte(`{}`))
	entry, _ = writer.Create("../escape")
	_, _ = entry.Write([]byte("x"))
	_ = writer.Close()
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Validate(archive); err == nil {
		t.Fatal("path traversal archive accepted")
	}
}

func TestValidateRejectsMalformedSettings(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "bad-settings.zip")
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	manifest, _ := json.Marshal(Manifest{Format: Format, Version: Version})
	entry, _ := writer.Create(ManifestName)
	_, _ = entry.Write(manifest)
	entry, _ = writer.Create("accounts/settings.json")
	_, _ = entry.Write([]byte(`not json`))
	_ = writer.Close()
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Validate(archive); err == nil {
		t.Fatal("archive with malformed accounts/settings.json accepted")
	}
}

func TestValidateRequiresSettings(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "empty.zip")
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	manifest, _ := json.Marshal(Manifest{Format: Format, Version: Version})
	entry, _ := writer.Create(ManifestName)
	_, _ = entry.Write(manifest)
	entry, _ = writer.Create("accounts/account.json")
	_, _ = entry.Write([]byte(`{}`))
	_ = writer.Close()
	if err := os.WriteFile(archive, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Validate(archive); err == nil {
		t.Fatal("archive without settings accepted")
	}
}
