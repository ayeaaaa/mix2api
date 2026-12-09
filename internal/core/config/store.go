// Package config provides the persistent JSON settings store.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// utf8BOM is the byte-order mark Windows editors prepend to UTF-8 files. The
// decoder would otherwise reject the whole document; v1 reads with
// encoding="utf-8-sig", so strip the same prefix before parsing.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// LoadError describes a settings.json that exists but cannot be parsed. The
// fields match v1's settings_load_error() payload so the panel can render the
// same diagnostic.
type LoadError struct {
	Path    string `json:"path"`
	Message string `json:"error"`
	Backup  string `json:"backup"`
}

// CorruptError is returned by Merge/Update when the existing file failed to
// parse. Writing would replace the operator's broken-but-recoverable file with
// a fresh empty document, so the write is refused instead.
type CorruptError struct {
	Path    string
	Message string
	Backup  string
}

func (e *CorruptError) Error() string {
	backup := e.Backup
	if backup == "" {
		backup = e.Path
	}
	return fmt.Sprintf("settings.json 解析失败 (%s)，已拒绝覆盖原文件；损坏备份位于 %s", e.Message, backup)
}

// AsError converts a recorded load failure into the write-path error. It is
// nil-safe so callers can use it directly after LoadError().
func (e *LoadError) AsError() error {
	if e == nil {
		return nil
	}
	return &CorruptError{Path: e.Path, Message: e.Message, Backup: e.Backup}
}

// Store is a JSON settings file at Path.
type Store struct {
	Path string
}

// mergeLocks serializes read-modify-write cycles by file path. Multiple Store
// values may point at the same settings file (for example the command-level
// store and a provider-owned store), so a per-Store mutex is not sufficient.
var mergeLocks sync.Map

// loadErrors tracks the last parse failure per settings path. v1 keeps the same
// state process-wide because several Store values share one file; the key is
// the absolute, cleaned path.
var (
	loadErrorMu sync.Mutex
	loadErrors  = map[string]*loadErrorRecord{}
)

type loadErrorRecord struct {
	statKey string
	info    LoadError
}

func mergeLock(path string) *sync.Mutex {
	value, _ := mergeLocks.LoadOrStore(storeKey(path), &sync.Mutex{})
	return value.(*sync.Mutex)
}

func storeKey(path string) string {
	key := path
	if absolute, err := filepath.Abs(path); err == nil {
		key = absolute
	}
	return filepath.Clean(key)
}

func fileStatKey(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

// New returns a Store backed by path.
func New(path string) *Store {
	return &Store{Path: path}
}

// Load reads the settings file as a JSON object. A missing file yields an
// empty map and no error. A malformed file also yields an empty map so the
// caller can keep serving, but the failure is recorded and exposed by
// LoadError(); Merge and Update refuse to overwrite that file. Numbers are
// decoded as json.Number so they round-trip without precision loss.
func (s *Store) Load() (map[string]any, error) {
	f, err := os.Open(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			clearLoadError(s.Path)
			return map[string]any{}, nil
		}
		return nil, err
	}
	defer f.Close()

	statKey := fileStatKey(s.Path)
	data, err := io.ReadAll(f)
	if err != nil {
		// A directory or unreadable handle is treated like an unparseable
		// document: keep serving an empty view but refuse to overwrite it.
		recordLoadError(s.Path, statKey, err)
		return map[string]any{}, nil
	}
	data = bytes.TrimPrefix(data, utf8BOM)

	settings, err := decodeSettings(bytes.NewReader(data))
	if err != nil {
		recordLoadError(s.Path, statKey, err)
		return map[string]any{}, nil
	}
	clearLoadError(s.Path)
	return settings, nil
}

// LoadError reports the current parse failure for this settings file, or nil
// when the file is absent or valid. It re-reads the file so a repaired document
// clears the state immediately.
func (s *Store) LoadError() *LoadError {
	if s == nil || strings.TrimSpace(s.Path) == "" {
		return nil
	}
	_, _ = s.Load()
	return s.currentLoadError()
}

func (s *Store) currentLoadError() *LoadError {
	if s == nil || strings.TrimSpace(s.Path) == "" {
		return nil
	}
	loadErrorMu.Lock()
	defer loadErrorMu.Unlock()
	record := loadErrors[storeKey(s.Path)]
	if record == nil {
		return nil
	}
	info := record.info
	return &info
}

func recordLoadError(path, statKey string, cause error) {
	key := storeKey(path)
	loadErrorMu.Lock()
	defer loadErrorMu.Unlock()
	if previous := loadErrors[key]; previous != nil && previous.statKey == statKey {
		return
	}
	backup := preserveCorruptCopy(path)
	loadErrors[key] = &loadErrorRecord{
		statKey: statKey,
		info: LoadError{
			Path:    path,
			Message: cause.Error(),
			Backup:  backup,
		},
	}
}

// preserveCorruptCopy keeps one .corrupt-<timestamp> copy per broken file
// state. Repeated reads with an unchanged file must not spam backups.
func preserveCorruptCopy(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	stamp := time.Now().Format("20060102-150405")
	candidate := path + ".corrupt-" + stamp
	if _, err := os.Stat(candidate); err == nil {
		candidate = fmt.Sprintf("%s.corrupt-%s-%d", path, stamp, time.Now().UnixNano())
	}
	if err := os.WriteFile(candidate, data, 0o600); err != nil {
		return ""
	}
	return candidate
}

func clearLoadError(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	key := storeKey(path)
	loadErrorMu.Lock()
	delete(loadErrors, key)
	loadErrorMu.Unlock()
}

func decodeSettings(r io.Reader) (map[string]any, error) {
	settings := map[string]any{}
	dec := json.NewDecoder(r)
	dec.UseNumber()
	if err := dec.Decode(&settings); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("config: trailing data after JSON object")
	}
	if settings == nil {
		return map[string]any{}, nil
	}
	return settings, nil
}

// Merge recursively merges patch into the current settings, writes the result
// atomically, and returns the merged settings. Map values are merged; all
// other values, including arrays, replace the previous value. Keys absent from
// patch are preserved, including unknown nested keys.
//
// The load/merge/write cycle is serialized across Store values that share the
// same file path, so two concurrent patches cannot lose each other's keys.
func (s *Store) Merge(patch map[string]any) (map[string]any, error) {
	lock := mergeLock(s.Path)
	lock.Lock()
	defer lock.Unlock()

	current, err := s.Load()
	if err != nil {
		return nil, err
	}
	if corrupt := s.currentLoadError(); corrupt != nil {
		return nil, corrupt.AsError()
	}
	merged := mergeMaps(current, patch)
	if err := s.write(merged); err != nil {
		return nil, err
	}
	clearLoadError(s.Path)
	return merged, nil
}

// Update applies fn to the current settings and atomically writes the result.
// It is the read-modify-write primitive for callers that must delete legacy
// keys, which Merge cannot express because it only adds or replaces values.
// The whole cycle is serialized with Merge across Store values sharing a path.
func (s *Store) Update(fn func(map[string]any) error) (map[string]any, error) {
	lock := mergeLock(s.Path)
	lock.Lock()
	defer lock.Unlock()

	current, err := s.Load()
	if err != nil {
		return nil, err
	}
	if corrupt := s.currentLoadError(); corrupt != nil {
		return nil, corrupt.AsError()
	}
	if fn != nil {
		if err := fn(current); err != nil {
			return nil, err
		}
	}
	if err := s.write(current); err != nil {
		return nil, err
	}
	clearLoadError(s.Path)
	return current, nil
}

func mergeMaps(dst, patch map[string]any) map[string]any {
	if dst == nil {
		dst = map[string]any{}
	}
	for key, value := range patch {
		patchMap, patchIsMap := value.(map[string]any)
		dstMap, dstIsMap := dst[key].(map[string]any)
		if patchIsMap && dstIsMap {
			dst[key] = mergeMaps(dstMap, patchMap)
			continue
		}
		dst[key] = value
	}
	return dst
}

// write replaces Path with settings atomically: the data is written to a
// temporary file in the same directory, synced, closed, and renamed over the
// target. The resulting file is mode 0600 on POSIX systems.
func (s *Store) write(settings map[string]any) error {
	dir := filepath.Dir(s.Path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(s.Path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("config: create temp file: %w", err)
	}
	tmp := f.Name()
	remove := func() { _ = os.Remove(tmp) }

	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		remove()
		return fmt.Errorf("config: chmod temp file: %w", err)
	}
	if err := json.NewEncoder(f).Encode(settings); err != nil {
		_ = f.Close()
		remove()
		return fmt.Errorf("config: encode settings: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		remove()
		return fmt.Errorf("config: sync temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		remove()
		return fmt.Errorf("config: close temp file: %w", err)
	}
	if err := os.Rename(tmp, s.Path); err != nil {
		remove()
		return fmt.Errorf("config: replace settings: %w", err)
	}

	// Persist the rename itself. Directory fsync is not supported everywhere,
	// so failure here is best effort; the file data is already synced.
	if dirFile, err := os.Open(dir); err == nil {
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}
