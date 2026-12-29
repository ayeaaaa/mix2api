package workbuddy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	deviceTokenTTL          = 5 * time.Second
	maxDeviceToken          = 131072
	deviceTokenPushFile     = ".wb-device-tokens.state"
	deviceTokenPushMaxBytes = 32 << 20
	maxPushedDeviceAccounts = 2048
	maxDeviceTokenTTL       = 86400
)

type upstreamDeviceConfig struct {
	DeviceToken     string `json:"device_token"`
	DeviceTokenFile string `json:"device_token_file"`
	DeviceTokenIntl bool   `json:"device_token_intl"`
}

type deviceTokenFileCacheEntry struct {
	token string
	at    time.Time
}

type pushedDeviceTokenEntry struct {
	Token     string  `json:"token"`
	UpdatedAt float64 `json:"updated_at"`
	ExpiresAt float64 `json:"expires_at"`
}

type pushedDeviceTokenState struct {
	Global   *pushedDeviceTokenEntry           `json:"global"`
	Accounts map[string]pushedDeviceTokenEntry `json:"accounts"`
}

type pushedDeviceTokenCacheEntry struct {
	state pushedDeviceTokenState
	at    time.Time
}

var (
	deviceTokenCacheMu sync.Mutex
	deviceTokenFiles   = map[string]deviceTokenFileCacheEntry{}
	deviceTokenPushes  = map[string]pushedDeviceTokenCacheEntry{}
	deviceTokenClock   = time.Now
)

func ResetDeviceTokenCache() {
	deviceTokenCacheMu.Lock()
	deviceTokenFiles = map[string]deviceTokenFileCacheEntry{}
	deviceTokenPushes = map[string]pushedDeviceTokenCacheEntry{}
	deviceTokenCacheMu.Unlock()
}

func sanitizeDeviceTokenUID(uid string) string {
	uid = strings.TrimSpace(uid)
	if uid == "" || len(uid) > 128 {
		return ""
	}
	for i := 0; i < len(uid); i++ {
		c := uid[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return ""
	}
	return uid
}

func validDeviceToken(token string) bool {
	if token == "" || len(token) > maxDeviceToken {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] < 0x21 || token[i] > 0x7e {
			return false
		}
	}
	return true
}

func cleanDeviceToken(raw string) (string, error) {
	token := strings.TrimSpace(raw)
	if token == "" {
		return "", errors.New("device token must not be empty")
	}
	if len(token) > maxDeviceToken {
		return "", fmt.Errorf("device token too large (max %d bytes)", maxDeviceToken)
	}
	if !validDeviceToken(token) {
		return "", errors.New("device token must be single-line visible ASCII")
	}
	return token, nil
}

func readUpstreamDeviceConfig(dir string) upstreamDeviceConfig {
	if strings.TrimSpace(dir) == "" {
		return upstreamDeviceConfig{}
	}
	raw := readSettingsRaw(dir)
	cfg := upstreamDeviceConfig{}
	if upstream, ok := raw["upstream"].(map[string]any); ok {
		cfg.DeviceToken, _ = upstream["device_token"].(string)
		cfg.DeviceTokenFile, _ = upstream["device_token_file"].(string)
		cfg.DeviceTokenIntl, _ = upstream["device_token_intl"].(bool)
	}
	cfg.DeviceToken = strings.TrimSpace(cfg.DeviceToken)
	cfg.DeviceTokenFile = strings.TrimSpace(cfg.DeviceTokenFile)
	return cfg
}

func deviceTokenAllowedForRealm(cfg upstreamDeviceConfig, realm string) bool {
	switch strings.ToLower(strings.TrimSpace(realm)) {
	case realmCN:
		return true
	case realmIntl:
		return cfg.DeviceTokenIntl
	case "":
		return true
	default:
		return false
	}
}

func readDeviceTokenFile(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	now := deviceTokenClock()
	deviceTokenCacheMu.Lock()
	if entry, ok := deviceTokenFiles[path]; ok && now.Sub(entry.at) < deviceTokenTTL {
		token := entry.token
		deviceTokenCacheMu.Unlock()
		return token
	}
	deviceTokenCacheMu.Unlock()

	token := ""
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() <= maxDeviceToken+64 {
		if raw, err := os.ReadFile(path); err == nil {
			candidate := strings.TrimSpace(string(raw))
			if validDeviceToken(candidate) {
				token = candidate
			}
		}
	}
	deviceTokenCacheMu.Lock()
	deviceTokenFiles[path] = deviceTokenFileCacheEntry{token: token, at: now}
	deviceTokenCacheMu.Unlock()
	return token
}

func readDeviceTokenSource(path, uid string) (token string, isDir bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	if !info.IsDir() {
		return readDeviceTokenFile(path), false
	}
	name := "default"
	if uid != "" {
		name = sanitizeDeviceTokenUID(uid)
		if name == "" {
			return "", true
		}
	}
	for _, candidate := range []string{
		filepath.Join(path, name+".txt"),
		filepath.Join(path, name),
	} {
		if fi, err := os.Stat(candidate); err == nil && fi.Mode().IsRegular() {
			return readDeviceTokenFile(candidate), true
		}
	}
	return "", true
}

func clonePushedDeviceTokenState(state pushedDeviceTokenState) pushedDeviceTokenState {
	out := pushedDeviceTokenState{}
	if state.Global != nil {
		global := *state.Global
		out.Global = &global
	}
	if len(state.Accounts) > 0 {
		out.Accounts = make(map[string]pushedDeviceTokenEntry, len(state.Accounts))
		for uid, entry := range state.Accounts {
			out.Accounts[uid] = entry
		}
	}
	return out
}

func prunePushedDeviceTokens(raw pushedDeviceTokenState, now float64) pushedDeviceTokenState {
	out := pushedDeviceTokenState{}
	if raw.Global != nil {
		token := strings.TrimSpace(raw.Global.Token)
		if validDeviceToken(token) && (raw.Global.ExpiresAt <= 0 || now < raw.Global.ExpiresAt) {
			entry := *raw.Global
			entry.Token = token
			out.Global = &entry
		}
	}
	if len(raw.Accounts) > 0 {
		for uid, entry := range raw.Accounts {
			cleanUID := sanitizeDeviceTokenUID(uid)
			token := strings.TrimSpace(entry.Token)
			if cleanUID == "" || !validDeviceToken(token) {
				continue
			}
			if entry.ExpiresAt > 0 && now >= entry.ExpiresAt {
				continue
			}
			if out.Accounts == nil {
				out.Accounts = map[string]pushedDeviceTokenEntry{}
			}
			entry.Token = token
			out.Accounts[cleanUID] = entry
		}
	}
	return out
}

func readPushedDeviceTokens(dir string) pushedDeviceTokenState {
	return loadPushedDeviceTokens(dir, true)
}

func loadPushedDeviceTokens(dir string, useCache bool) pushedDeviceTokenState {
	if strings.TrimSpace(dir) == "" {
		return pushedDeviceTokenState{}
	}
	key := filepath.Clean(dir)
	now := deviceTokenClock()
	nowUnix := float64(now.UnixNano()) / 1e9
	if useCache {
		deviceTokenCacheMu.Lock()
		if entry, ok := deviceTokenPushes[key]; ok && now.Sub(entry.at) < deviceTokenTTL {
			state := entry.state
			deviceTokenCacheMu.Unlock()
			return prunePushedDeviceTokens(state, nowUnix)
		}
		deviceTokenCacheMu.Unlock()
	}

	var raw pushedDeviceTokenState
	pushPath := filepath.Join(dir, deviceTokenPushFile)
	if info, err := os.Stat(pushPath); err == nil && info.Mode().IsRegular() && info.Size() <= deviceTokenPushMaxBytes {
		if data, err := os.ReadFile(pushPath); err == nil && utf8.Valid(data) {
			_ = json.Unmarshal(data, &raw)
		}
	}
	pruned := prunePushedDeviceTokens(raw, nowUnix)
	deviceTokenCacheMu.Lock()
	deviceTokenPushes[key] = pushedDeviceTokenCacheEntry{state: pruned, at: now}
	deviceTokenCacheMu.Unlock()
	return pruned
}

func writePushedDeviceTokens(dir string, state pushedDeviceTokenState) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("accounts directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	pushPath := filepath.Join(dir, deviceTokenPushFile)
	if state.Global == nil && len(state.Accounts) == 0 {
		if err := os.Remove(pushPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		deviceTokenCacheMu.Lock()
		delete(deviceTokenPushes, filepath.Clean(dir))
		deviceTokenCacheMu.Unlock()
		return nil
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".wb-devtok-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, pushPath); err != nil {
		return err
	}
	cleanup = false
	_ = os.Chmod(pushPath, 0o600)
	deviceTokenCacheMu.Lock()
	delete(deviceTokenPushes, filepath.Clean(dir))
	deviceTokenCacheMu.Unlock()
	return nil
}

// SetPushedDeviceToken validates and persists a pushed global or per-UID
// device token in <accounts_dir>/.wb-device-tokens.state.
func SetPushedDeviceToken(dir, token, uid string, ttlSeconds int) error {
	cleanToken, err := cleanDeviceToken(token)
	if err != nil {
		return err
	}
	cleanUID := ""
	if strings.TrimSpace(uid) != "" {
		cleanUID = sanitizeDeviceTokenUID(uid)
		if cleanUID == "" {
			return errors.New("invalid account uid")
		}
	}
	if ttlSeconds < 0 || ttlSeconds > maxDeviceTokenTTL {
		return fmt.Errorf("ttl_seconds out of range (0..%d)", maxDeviceTokenTTL)
	}
	now := deviceTokenClock()
	entry := pushedDeviceTokenEntry{
		Token:     cleanToken,
		UpdatedAt: float64(now.UnixNano()) / 1e9,
	}
	if ttlSeconds > 0 {
		entry.ExpiresAt = entry.UpdatedAt + float64(ttlSeconds)
	}
	// Writes must merge against the on-disk state, not the 5s read cache, so a
	// feeder/process updating .wb-device-tokens.state cannot be clobbered.
	state := clonePushedDeviceTokenState(loadPushedDeviceTokens(dir, false))
	if cleanUID != "" {
		if _, exists := state.Accounts[cleanUID]; !exists && len(state.Accounts) >= maxPushedDeviceAccounts {
			return fmt.Errorf("too many pushed accounts (max %d)", maxPushedDeviceAccounts)
		}
		if state.Accounts == nil {
			state.Accounts = map[string]pushedDeviceTokenEntry{}
		}
		state.Accounts[cleanUID] = entry
	} else {
		state.Global = &entry
	}
	return writePushedDeviceTokens(dir, state)
}

// ClearPushedDeviceToken clears the global, one UID, or every pushed token.
func ClearPushedDeviceToken(dir, uid string, clearAll bool) error {
	state := clonePushedDeviceTokenState(loadPushedDeviceTokens(dir, false))
	if clearAll {
		state = pushedDeviceTokenState{}
	} else if strings.TrimSpace(uid) != "" {
		if cleanUID := sanitizeDeviceTokenUID(uid); cleanUID != "" {
			delete(state.Accounts, cleanUID)
		}
	} else {
		state.Global = nil
	}
	return writePushedDeviceTokens(dir, state)
}

func authDeviceToken(auth Auth) string {
	for _, key := range []string{"deviceToken", "device_token", "device-token"} {
		raw, ok := auth.Extra[key]
		if !ok {
			continue
		}
		var token string
		if json.Unmarshal(raw, &token) == nil && strings.TrimSpace(token) != "" {
			return strings.TrimSpace(token)
		}
	}
	return ""
}

// resolveDeviceTokenWithSource implements the five-layer upstream v2.9.4
// precedence: per-UID push, file/dir, global push, account JSON, global static.
func resolveDeviceTokenWithSource(dir, realm, uid, accountToken string) (string, string) {
	cfg := readUpstreamDeviceConfig(dir)
	if realm != "" && !deviceTokenAllowedForRealm(cfg, realm) {
		return "", "disabled"
	}
	cleanUID := sanitizeDeviceTokenUID(uid)
	pushed := readPushedDeviceTokens(dir)
	if cleanUID != "" {
		if entry, ok := pushed.Accounts[cleanUID]; ok && entry.Token != "" {
			return entry.Token, "push-account"
		}
	}
	if cfg.DeviceTokenFile != "" {
		token, isDir := readDeviceTokenSource(cfg.DeviceTokenFile, cleanUID)
		if isDir {
			if uid != "" {
				if token != "" {
					return token, "file-account"
				}
				return "", "none"
			}
			if token != "" {
				return token, "file-default"
			}
		} else if token != "" {
			return token, "file"
		}
	}
	if pushed.Global != nil && pushed.Global.Token != "" {
		return pushed.Global.Token, "push-global"
	}
	if token := strings.TrimSpace(accountToken); validDeviceToken(token) {
		return token, "account"
	}
	perUIDOnly := len(pushed.Accounts) > 0 && pushed.Global == nil
	if uid != "" && perUIDOnly {
		return "", "none"
	}
	if validDeviceToken(cfg.DeviceToken) {
		return cfg.DeviceToken, "static"
	}
	return "", "none"
}

// ResolveDeviceToken returns the legacy global device token resolution (no
// realm gate). New code should use ResolveDeviceTokenForAccount.
func ResolveDeviceToken(dir string) (string, error) {
	token, _ := resolveDeviceTokenWithSource(dir, "", "", "")
	return token, nil
}

// ResolveDeviceTokenForAccount resolves the account's X-Device-Token with the
// upstream five-layer precedence and realm boundary (CN default on, intl opt-in).
func ResolveDeviceTokenForAccount(dir, realm, uid, accountToken string) string {
	token, _ := resolveDeviceTokenWithSource(dir, realm, uid, accountToken)
	return token
}

// DeviceTokenStatus returns redacted diagnostics for the device-token config.
func DeviceTokenStatus(dir, realm, uid, accountToken string) map[string]any {
	cfg := readUpstreamDeviceConfig(dir)
	pushed := readPushedDeviceTokens(dir)
	uids := make([]string, 0, len(pushed.Accounts))
	for uid := range pushed.Accounts {
		uids = append(uids, uid)
	}
	sort.Strings(uids)
	token, source := resolveDeviceTokenWithSource(dir, realm, uid, accountToken)
	return map[string]any{
		"ok":                   true,
		"device_token_intl":    cfg.DeviceTokenIntl,
		"static_configured":    validDeviceToken(cfg.DeviceToken),
		"file_configured":      cfg.DeviceTokenFile != "",
		"global_pushed":        pushed.Global != nil,
		"pushed_accounts":      len(pushed.Accounts),
		"pushed_account_uids":  uids,
		"resolved_source":      source,
		"resolved_token_bytes": len(token),
		"ttl_seconds":          int(deviceTokenTTL / time.Second),
		"max_bytes":            maxDeviceToken,
	}
}
