package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// workBuddyAccountProbe intentionally matches the v1 credential-file shape.
// Notification config and state live beside provider account files, so a path
// collision (or an old account named "notifications") must never be treated as
// notification data and overwritten.
type workBuddyAccountProbe struct {
	UID          json.RawMessage `json:"uid"`
	AccessToken  json.RawMessage `json:"accessToken"`
	RefreshToken json.RawMessage `json:"refreshToken"`
}

func looksLikeWorkBuddyAccount(data []byte) bool {
	var probe workBuddyAccountProbe
	if err := json.Unmarshal(data, &probe); err != nil {
		return false
	}
	return len(probe.UID) > 0 && (len(probe.AccessToken) > 0 || len(probe.RefreshToken) > 0)
}

// ensureNotWorkBuddyAccount refuses to read or replace a file that looks like a
// WorkBuddy credential. Missing files are fine.
func ensureNotWorkBuddyAccount(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if looksLikeWorkBuddyAccount(data) {
		return fmt.Errorf("refusing to use WorkBuddy account file %s as notification data", filepath.Base(path))
	}
	return nil
}
