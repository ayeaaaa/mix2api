// Package backup owns the panel-only full backup and startup restore path.
// Archives contain credentials in plaintext, so callers must keep temporary
// files private and never expose the archive outside a panel session.
package backup

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	Format              = "mix2api-backup"
	Version             = 1
	ManifestName        = "manifest.json"
	PendingName         = ".restore-pending.zip"
	PreviousName        = "backup-previous.zip"
	MaxArchiveBytes     = int64(1 << 30)
	MaxUncompressed     = int64(2 << 30)
	MaxFiles            = 100000
	maxSettingsBytes    = int64(16 << 20)
	stagingAccountsName = ".restore-staging-accounts"
	stagingUsageName    = ".restore-staging-usage"
)

// Manifest is the first logical member of every archive.
type Manifest struct {
	Format    string `json:"format"`
	Version   int    `json:"version"`
	CreatedAt string `json:"created_at"`
}

// Create writes a private temporary archive and returns its path. The caller
// must remove the file after serving it.
func Create(accountsDir, usageDir string) (string, error) {
	file, err := os.CreateTemp("", "mix2api-backup-*.zip")
	if err != nil {
		return "", err
	}
	name := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	if err := CreateToFile(accountsDir, usageDir, name); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// CreateToFile writes a complete archive to target using a private temporary
// file and an atomic rename.
func CreateToFile(accountsDir, usageDir, target string) error {
	if strings.TrimSpace(accountsDir) == "" || strings.TrimSpace(usageDir) == "" {
		return errors.New("backup: accounts and usage directories are required")
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".restore-previous-*.zip")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	writer := zip.NewWriter(temp)
	if err := writeManifest(writer); err != nil {
		_ = writer.Close()
		_ = temp.Close()
		return err
	}
	if err := addTree(writer, accountsDir, "accounts"); err != nil {
		_ = writer.Close()
		_ = temp.Close()
		return err
	}
	if err := addTree(writer, usageDir, "usage"); err != nil {
		_ = writer.Close()
		_ = temp.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tempName, 0o600); err != nil {
		return err
	}
	return os.Rename(tempName, target)
}

func writeManifest(writer *zip.Writer) error {
	body, err := json.Marshal(Manifest{
		Format: Format, Version: Version, CreatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	file, err := writer.Create(ManifestName)
	if err != nil {
		return err
	}
	_, err = file.Write(append(body, '\n'))
	return err
}

func addTree(writer *zip.Writer, root, prefix string) error {
	return filepath.WalkDir(root, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) && name == root {
				return nil
			}
			return walkErr
		}
		if name == root {
			return nil
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if skipName(rel, entry) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = prefix + "/" + filepath.ToSlash(rel)
		header.Method = zip.Deflate
		file, err := writer.CreateHeader(header)
		if err != nil {
			return err
		}
		source, err := os.Open(name)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(file, source)
		closeErr := source.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func skipName(rel string, entry fs.DirEntry) bool {
	base := filepath.Base(rel)
	if entry.IsDir() {
		return strings.HasPrefix(base, ".restore-staging")
	}
	switch {
	case base == PendingName, base == PreviousName:
		return true
	case strings.HasPrefix(base, ".restore-"):
		return true
	case strings.HasPrefix(base, "backup-previous-"):
		return true
	default:
		return false
	}
}

// Validate checks archive paths, member types and the manifest before any file
// is written to the live data directories.
func Validate(archive string) (Manifest, error) {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return Manifest{}, fmt.Errorf("backup: open archive: %w", err)
	}
	defer reader.Close()
	if len(reader.File) > MaxFiles {
		return Manifest{}, errors.New("backup: archive contains too many files")
	}
	var manifest Manifest
	seen := map[string]bool{}
	var total uint64
	haveSettings := false
	for _, file := range reader.File {
		name := file.Name
		if strings.Contains(name, "\\") {
			return Manifest{}, fmt.Errorf("backup: invalid member %q", name)
		}
		clean := path.Clean(name)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
			return Manifest{}, fmt.Errorf("backup: unsafe member %q", name)
		}
		if file.Mode()&os.ModeSymlink != 0 {
			return Manifest{}, fmt.Errorf("backup: symlink member %q", name)
		}
		if clean != ManifestName && !strings.HasPrefix(clean, "accounts/") && !strings.HasPrefix(clean, "usage/") {
			return Manifest{}, fmt.Errorf("backup: unexpected member %q", name)
		}
		if seen[clean] {
			return Manifest{}, fmt.Errorf("backup: duplicate member %q", name)
		}
		seen[clean] = true
		base := path.Base(clean)
		if strings.HasPrefix(base, ".restore-") || base == PreviousName || strings.HasPrefix(base, "backup-previous-") {
			return Manifest{}, fmt.Errorf("backup: restore artifact member %q", name)
		}
		if file.FileInfo().IsDir() {
			continue
		}
		if file.UncompressedSize64 > uint64(MaxUncompressed) ||
			total > uint64(MaxUncompressed)-file.UncompressedSize64 {
			return Manifest{}, errors.New("backup: archive expands beyond the size limit")
		}
		total += file.UncompressedSize64
		if clean == ManifestName {
			body, err := readMember(file, 64<<10)
			if err != nil {
				return Manifest{}, err
			}
			if err := json.Unmarshal(body, &manifest); err != nil {
				return Manifest{}, errors.New("backup: invalid manifest")
			}
			continue
		}
		if clean == "accounts/settings.json" {
			body, err := readMember(file, maxSettingsBytes)
			if err != nil {
				return Manifest{}, fmt.Errorf("backup: read settings: %w", err)
			}
			if int64(len(body)) > maxSettingsBytes {
				return Manifest{}, errors.New("backup: accounts/settings.json is too large")
			}
			var settings map[string]any
			if err := json.Unmarshal(body, &settings); err != nil || settings == nil {
				return Manifest{}, errors.New("backup: accounts/settings.json is not a valid JSON object")
			}
			haveSettings = true
		}
	}
	if manifest.Format != Format || manifest.Version != Version {
		return Manifest{}, errors.New("backup: unsupported archive format or version")
	}
	if !haveSettings {
		return Manifest{}, errors.New("backup: accounts/settings.json is missing")
	}
	return manifest, nil
}

func readMember(file *zip.File, limit int64) ([]byte, error) {
	reader, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(io.LimitReader(reader, limit+1))
}

// Stage validates source and atomically publishes it as the pending restore.
func Stage(source, accountsDir string) error {
	if strings.TrimSpace(accountsDir) == "" {
		return errors.New("backup: accounts directory is required")
	}
	if _, err := Validate(source); err != nil {
		return err
	}
	if err := os.MkdirAll(accountsDir, 0o700); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	temp, err := os.CreateTemp(accountsDir, ".restore-upload-*.zip")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := io.Copy(temp, io.LimitReader(input, MaxArchiveBytes+1)); err != nil {
		_ = temp.Close()
		return err
	}
	if info, err := temp.Stat(); err != nil || info.Size() > MaxArchiveBytes {
		_ = temp.Close()
		if err != nil {
			return err
		}
		return errors.New("backup: archive is too large")
	}
	if err := temp.Close(); err != nil {
		return err
	}
	pending := filepath.Join(accountsDir, PendingName)
	_ = os.Remove(pending)
	return os.Rename(tempName, pending)
}

// ApplyPending applies a validated pending archive at startup. It snapshots the
// current accounts and usage data first, then replaces both trees. It is a
// no-op when no pending archive exists.
func ApplyPending(accountsDir, usageDir string) error {
	if strings.TrimSpace(accountsDir) == "" || strings.TrimSpace(usageDir) == "" {
		return nil
	}
	pending := filepath.Join(accountsDir, PendingName)
	if _, err := os.Stat(pending); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := Validate(pending); err != nil {
		return fmt.Errorf("backup: pending restore is invalid: %w", err)
	}
	if err := CreateToFile(accountsDir, usageDir, filepath.Join(accountsDir, PreviousName)); err != nil {
		return fmt.Errorf("backup: preserve previous data: %w", err)
	}
	stagingAccounts := filepath.Join(accountsDir, stagingAccountsName)
	stagingUsage := filepath.Join(usageDir, stagingUsageName)
	_ = os.RemoveAll(stagingAccounts)
	_ = os.RemoveAll(stagingUsage)
	if err := os.MkdirAll(stagingAccounts, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(stagingUsage, 0o700); err != nil {
		return err
	}
	reader, err := zip.OpenReader(pending)
	if err != nil {
		return err
	}
	var written int64
	for _, file := range reader.File {
		name := path.Clean(file.Name)
		if name == ManifestName || file.FileInfo().IsDir() {
			continue
		}
		var root, relative string
		switch {
		case strings.HasPrefix(name, "accounts/"):
			root, relative = stagingAccounts, strings.TrimPrefix(name, "accounts/")
		case strings.HasPrefix(name, "usage/"):
			root, relative = stagingUsage, strings.TrimPrefix(name, "usage/")
		default:
			continue
		}
		target := filepath.Join(root, filepath.FromSlash(relative))
		if !within(root, target) {
			_ = reader.Close()
			return fmt.Errorf("backup: unsafe restore member %q", name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			_ = reader.Close()
			return err
		}
		source, err := file.Open()
		if err != nil {
			_ = reader.Close()
			return err
		}
		destination, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			_ = source.Close()
			_ = reader.Close()
			return err
		}
		writtenNow, copyErr := copyLimited(destination, source, MaxUncompressed-written)
		written += writtenNow
		closeSource := source.Close()
		closeDestination := destination.Close()
		if copyErr != nil {
			_ = reader.Close()
			return copyErr
		}
		if closeSource != nil {
			_ = reader.Close()
			return closeSource
		}
		if closeDestination != nil {
			_ = reader.Close()
			return closeDestination
		}
	}
	_ = reader.Close()
	if err := replaceTree(accountsDir, stagingAccounts); err != nil {
		return err
	}
	if err := replaceTree(usageDir, stagingUsage); err != nil {
		return err
	}
	_ = os.RemoveAll(stagingAccounts)
	_ = os.RemoveAll(stagingUsage)
	return os.Remove(pending)
}

func replaceTree(target, staging string) error {
	entries, err := os.ReadDir(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".restore-") || name == PreviousName {
			continue
		}
		if err := os.RemoveAll(filepath.Join(target, name)); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(target, 0o700); err != nil {
		return err
	}
	entries, err = os.ReadDir(staging)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.Rename(filepath.Join(staging, entry.Name()), filepath.Join(target, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// copyLimited copies at most limit bytes and reports an error when the source
// has more. It enforces the real decompressed size; ZIP headers are advisory
// and can be forged.
func copyLimited(dst io.Writer, src io.Reader, limit int64) (int64, error) {
	if limit < 0 {
		return 0, errors.New("backup: invalid size limit")
	}
	n, err := io.Copy(dst, io.LimitReader(src, limit+1))
	if n > limit {
		return n, errors.New("backup: archive expands beyond the size limit")
	}
	return n, err
}

func within(root, target string) bool {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
