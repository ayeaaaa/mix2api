package usage

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultRecentMaxRows is the v1 /usage/recent page cap when the setting is
// absent. MaxRecentMaxRows is the settings upper bound.
const (
	DefaultRecentMaxRows = 1000
	MaxRecentMaxRows     = 100000
)

// ErrPruneBusy is returned when another prune is already running.
var ErrPruneBusy = errors.New("usage: prune already running")

const pruneRollupAnchorTimeout = 30 * time.Second

// RetentionSettings controls raw ledger pruning. Zero disables each rule.
type RetentionSettings struct {
	Days    int `json:"retention_days"`
	MaxRows int `json:"retention_max_rows"`
}

// PruneOptions selects one prune run. Now defaults to time.Now.
type PruneOptions struct {
	RetentionSettings
	Now time.Time
}

// PruneResult is the API/status shape of one prune run.
type PruneResult struct {
	OK         bool   `json:"ok"`
	Skipped    bool   `json:"skipped"`
	Pruned     int    `json:"pruned"`
	Removed    int    `json:"removed"`
	Kept       int    `json:"kept"`
	Total      int    `json:"total"`
	Archive    string `json:"archive,omitempty"`
	Reason     string `json:"reason,omitempty"`
	StartedAt  string `json:"started_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// RetentionStatus is the GET /usage/retention payload.
type RetentionStatus struct {
	RecentMaxRows    int          `json:"recent_max_rows"`
	RetentionDays    int          `json:"retention_days"`
	RetentionMaxRows int          `json:"retention_max_rows"`
	LastPrune        *PruneResult `json:"last_prune"`
}

// pruneMu rejects overlapping prune runs instead of queueing them. appendMu
// (store.go) serializes the actual ledger rewrite with every append.
var pruneMu sync.Mutex

// PrunedLogPath returns the gzip aggregate archive paired with a ledger.
func PrunedLogPath(logPath string) string {
	if strings.TrimSpace(logPath) == "" {
		return ""
	}
	return logPath + ".pruned.gz"
}

// RecentMaxRows returns the live configured /usage/recent page cap. Zero
// means unlimited.
func (s *Service) RecentMaxRows() int {
	if s != nil && s.RecentMaxRowsFunc != nil {
		value := s.RecentMaxRowsFunc()
		if value < 0 {
			return 0
		}
		if value > MaxRecentMaxRows {
			return MaxRecentMaxRows
		}
		return value
	}
	return DefaultRecentMaxRows
}

// CurrentRetentionSettings returns the live retention settings.
func (s *Service) CurrentRetentionSettings() RetentionSettings {
	if s != nil && s.RetentionSettingsFunc != nil {
		settings := s.RetentionSettingsFunc()
		if settings.Days < 0 {
			settings.Days = 0
		}
		if settings.MaxRows < 0 {
			settings.MaxRows = 0
		}
		return settings
	}
	return RetentionSettings{}
}

// LastPrune returns a copy of the last prune result, or nil before any run.
func (s *Service) LastPrune() *PruneResult {
	if s == nil {
		return nil
	}
	s.pruneStatusMu.Lock()
	defer s.pruneStatusMu.Unlock()
	if s.lastPrune == nil {
		return nil
	}
	copy := *s.lastPrune
	return &copy
}

// RetentionStatus reports the current settings and last prune result.
func (s *Service) RetentionStatus() RetentionStatus {
	settings := s.CurrentRetentionSettings()
	return RetentionStatus{
		RecentMaxRows:    s.RecentMaxRows(),
		RetentionDays:    settings.Days,
		RetentionMaxRows: settings.MaxRows,
		LastPrune:        s.LastPrune(),
	}
}

// PruneConfigured runs retention using the live configured settings.
func (s *Service) PruneConfigured(ctx context.Context) (PruneResult, error) {
	return s.Prune(ctx, s.CurrentRetentionSettings())
}

// Prune removes raw rows selected by settings after archiving hourly
// aggregates and atomically replacing the ledger. The persistent rollup is
// synchronized before the replacement and re-anchored afterwards so historical
// aggregates survive pruning.
func (s *Service) Prune(ctx context.Context, settings RetentionSettings) (PruneResult, error) {
	if s == nil || s.Store == nil {
		return PruneResult{}, errors.New("usage: nil service")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.now()
	opts := PruneOptions{RetentionSettings: settings, Now: now}
	var beforeReplace func(int64, map[string]any) error
	var afterReplace func(int64) error
	if s.Rollup != nil {
		beforeReplace = func(size int64, position map[string]any) error {
			return s.Rollup.PreparePrune(ctx, s, size, position)
		}
		afterReplace = func(size int64) error {
			// The ledger is already replaced when this runs; a canceled request
			// must not leave the rollup checkpoint pointing at the old file.
			anchorCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pruneRollupAnchorTimeout)
			defer cancel()
			return s.Rollup.ResetPositionAfterPrune(anchorCtx, s, size)
		}
	}
	result, err := s.Store.prune(ctx, opts, beforeReplace, afterReplace)
	finished := s.now()
	result.StartedAt = now.Format(time.RFC3339)
	result.FinishedAt = finished.Format(time.RFC3339)
	result.DurationMS = finished.Sub(now).Milliseconds()
	if err != nil {
		result.OK = false
		result.Error = err.Error()
		if !errors.Is(err, ErrPruneBusy) {
			s.recordPrune(result)
		}
		return result, err
	}
	result.OK = true
	s.recordPrune(result)
	s.clearResultCache()
	return result, nil
}

func (s *Service) recordPrune(result PruneResult) {
	copy := result
	s.pruneStatusMu.Lock()
	s.lastPrune = &copy
	s.pruneStatusMu.Unlock()
}

func (s *Service) clearResultCache() {
	s.resultMu.Lock()
	s.resultCache = map[string]cachedResult{}
	s.queryETags = map[string]string{}
	s.resultMu.Unlock()
}

// Prune applies retention to the ledger. Default 0/0 settings are a no-op.
func (s *Store) Prune(opts PruneOptions) (PruneResult, error) {
	return s.prune(context.Background(), opts, nil, nil)
}

type pruneAggregateKey struct {
	hourStart int64
	realm     string
	model     string
	account   string
	key       string
}

type pruneAggregate struct {
	hourStart        int64
	realm            string
	model            string
	account          string
	key              string
	requests         int64
	errors           int64
	promptTokens     int64
	completionTokens int64
	reasoningTokens  int64
	cachedTokens     int64
	totalTokens      int64
	credit           float64
}

type pruneAggregateRecord struct {
	HourStart        int64   `json:"hour_start"`
	Hour             string  `json:"hour"`
	Realm            string  `json:"realm"`
	Model            string  `json:"model"`
	Account          string  `json:"account"`
	Key              string  `json:"key"`
	Count            int64   `json:"count"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	CachedTokens     int64   `json:"cached_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	Credit           float64 `json:"credit"`
}

func (s *Store) prune(ctx context.Context, opts PruneOptions, beforeReplace func(int64, map[string]any) error, afterReplace func(int64) error) (PruneResult, error) {
	result := PruneResult{OK: true}
	if s == nil {
		return result, errors.New("usage: nil store")
	}
	if strings.TrimSpace(s.Paths.Log) == "" {
		return result, errors.New("usage: empty usage log path")
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	started := time.Now()
	if opts.Days <= 0 && opts.MaxRows <= 0 {
		result.Skipped = true
		result.Reason = "retention disabled"
		result.StartedAt = opts.Now.Format(time.RFC3339)
		result.FinishedAt = opts.Now.Format(time.RFC3339)
		return result, nil
	}
	if !pruneMu.TryLock() {
		return result, ErrPruneBusy
	}
	defer pruneMu.Unlock()

	appendMu.Lock()
	defer appendMu.Unlock()

	logPath := s.Paths.Log
	file, err := os.Open(logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			result.Skipped = true
			result.Reason = "usage log not found"
			result.StartedAt = opts.Now.Format(time.RFC3339)
			result.FinishedAt = opts.Now.Format(time.RFC3339)
			return result, nil
		}
		return result, fmt.Errorf("usage: open ledger for prune: %w", err)
	}
	defer file.Close()

	cutoff := timeSeconds(opts.Now.Add(-time.Duration(opts.Days) * 24 * time.Hour))
	totalRows := 0
	eligibleRows := 0
	expiredRows := 0
	reader := bufio.NewReaderSize(file, 256*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 && bytes.HasSuffix(line, []byte("\n")) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				if row, ok := decodeRow(trimmed); ok {
					totalRows++
					if opts.Days > 0 && pruneRowExpired(row, cutoff) {
						expiredRows++
					} else {
						eligibleRows++
					}
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return result, fmt.Errorf("usage: read ledger for prune: %w", readErr)
		}
	}

	excess := 0
	if opts.MaxRows > 0 && eligibleRows > opts.MaxRows {
		excess = eligibleRows - opts.MaxRows
	}
	expectedRemoved := expiredRows + excess
	if expectedRemoved == 0 {
		result.Skipped = true
		result.Reason = "no rows matched retention"
		result.Total = totalRows
		result.Kept = totalRows
		result.StartedAt = opts.Now.Format(time.RFC3339)
		result.FinishedAt = opts.Now.Format(time.RFC3339)
		return result, nil
	}

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return result, fmt.Errorf("usage: rewind ledger for prune: %w", err)
	}
	dir := filepath.Dir(logPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return result, fmt.Errorf("usage: create ledger directory for prune: %w", err)
	}
	temp, err := os.CreateTemp(dir, ".usage-prune-*")
	if err != nil {
		return result, fmt.Errorf("usage: create prune temp file: %w", err)
	}
	tempName := temp.Name()
	replaced := false
	defer func() {
		if !replaced {
			_ = os.Remove(tempName)
		}
	}()
	mode := os.FileMode(0o644)
	if info, statErr := os.Stat(logPath); statErr == nil {
		mode = info.Mode().Perm()
	}
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return result, fmt.Errorf("usage: chmod prune temp file: %w", err)
	}
	writer := bufio.NewWriterSize(temp, 256*1024)

	aggregates := make(map[pruneAggregateKey]*pruneAggregate)
	reader = bufio.NewReaderSize(file, 256*1024)
	skipRemaining := excess
	removedCount := 0
	keptCount := 0
	for {
		if err := ctx.Err(); err != nil {
			_ = temp.Close()
			return result, err
		}
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			if !bytes.HasSuffix(line, []byte("\n")) {
				// Preserve a trailing fragment; readers ignore it until the
				// next append completes the line.
				if _, err := writer.Write(line); err != nil {
					_ = temp.Close()
					return result, fmt.Errorf("usage: write retained ledger: %w", err)
				}
			} else {
				trimmed := bytes.TrimSpace(line)
				if len(trimmed) == 0 {
					if _, err := writer.Write(line); err != nil {
						_ = temp.Close()
						return result, fmt.Errorf("usage: write retained ledger: %w", err)
					}
				} else if row, ok := decodeRow(trimmed); !ok {
					// Keep malformed lines untouched rather than discarding
					// hand-edited or unknown content.
					if _, err := writer.Write(line); err != nil {
						_ = temp.Close()
						return result, fmt.Errorf("usage: write retained ledger: %w", err)
					}
				} else {
					expired := opts.Days > 0 && pruneRowExpired(row, cutoff)
					if !expired && skipRemaining > 0 {
						expired = true
						skipRemaining--
					}
					if expired {
						removedCount++
						addPruneAggregate(aggregates, row, s.rowRealm(row))
					} else {
						keptCount++
						if _, err := writer.Write(line); err != nil {
							_ = temp.Close()
							return result, fmt.Errorf("usage: write retained ledger: %w", err)
						}
					}
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			_ = temp.Close()
			return result, fmt.Errorf("usage: read ledger for prune: %w", readErr)
		}
	}
	if removedCount != expectedRemoved {
		_ = temp.Close()
		return result, fmt.Errorf("usage: prune ledger changed during rewrite (removed %d, expected %d)", removedCount, expectedRemoved)
	}
	if err := writer.Flush(); err != nil {
		_ = temp.Close()
		return result, fmt.Errorf("usage: flush prune temp file: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return result, fmt.Errorf("usage: sync prune temp file: %w", err)
	}
	tempInfo, err := temp.Stat()
	if err != nil {
		_ = temp.Close()
		return result, fmt.Errorf("usage: stat prune temp file: %w", err)
	}
	newSize := tempInfo.Size()
	if err := temp.Close(); err != nil {
		return result, fmt.Errorf("usage: close prune temp file: %w", err)
	}

	archivePath := PrunedLogPath(logPath)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	archiveTemp, err := s.buildPrunedArchiveTemp(archivePath, aggregates)
	if err != nil {
		return result, fmt.Errorf("usage: prepare prune archive: %w", err)
	}
	defer func() {
		if archiveTemp != "" {
			_ = os.Remove(archiveTemp)
		}
	}()

	if beforeReplace != nil {
		var pendingPosition map[string]any
		if newSize > 0 {
			position, ok := CachePosition(tempName, newSize)
			if !ok {
				return result, errors.New("usage: build rollup position for prune")
			}
			position["log"] = logPath
			pendingPosition = position
		}
		if err := beforeReplace(newSize, pendingPosition); err != nil {
			return result, fmt.Errorf("usage: prepare rollup for prune: %w", err)
		}
	}
	if err := s.runPruneStage("before_publish"); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}

	ledgerBackup, err := backupExistingFile(logPath)
	if err != nil {
		return result, fmt.Errorf("usage: backup ledger before prune: %w", err)
	}
	archiveBackup, err := backupExistingFile(archivePath)
	if err != nil {
		if ledgerBackup != "" {
			_ = os.Remove(ledgerBackup)
		}
		return result, fmt.Errorf("usage: backup prune archive: %w", err)
	}
	cleanupBackups := func() {
		if ledgerBackup != "" {
			_ = os.Remove(ledgerBackup)
			ledgerBackup = ""
		}
		if archiveBackup != "" {
			_ = os.Remove(archiveBackup)
			archiveBackup = ""
		}
	}
	ledgerPublished := false
	archivePublished := false
	rollback := func() error {
		var firstErr error
		if ledgerPublished && ledgerBackup != "" {
			if err := s.renameFile(ledgerBackup, logPath); err != nil {
				if firstErr == nil {
					firstErr = err
				}
			} else {
				ledgerBackup = ""
				ledgerPublished = false
			}
		}
		if archivePublished {
			if archiveBackup != "" {
				if err := s.renameFile(archiveBackup, archivePath); err != nil {
					if firstErr == nil {
						firstErr = err
					}
				} else {
					archiveBackup = ""
					archivePublished = false
				}
			} else {
				if err := os.Remove(archivePath); err != nil && !errors.Is(err, os.ErrNotExist) {
					if firstErr == nil {
						firstErr = err
					}
				} else {
					archivePublished = false
				}
			}
		}
		return firstErr
	}

	if err := ctx.Err(); err != nil {
		cleanupBackups()
		return result, err
	}
	if err := s.renameFile(archiveTemp, archivePath); err != nil {
		cleanupBackups()
		return result, fmt.Errorf("usage: replace prune archive: %w", err)
	}
	archiveTemp = ""
	archivePublished = true
	if err := s.renameFile(tempName, logPath); err != nil {
		rollbackErr := rollback()
		if rollbackErr == nil {
			cleanupBackups()
			return result, fmt.Errorf("usage: replace ledger: %w", err)
		}
		return result, fmt.Errorf("usage: replace ledger: %w (rollback failed: %v)", err, rollbackErr)
	}
	replaced = true
	ledgerPublished = true
	if err := s.runPruneStage("after_rename"); err != nil {
		rollbackErr := rollback()
		if rollbackErr == nil {
			cleanupBackups()
			return result, err
		}
		return result, fmt.Errorf("usage: post-rename hook: %w (rollback failed: %v)", err, rollbackErr)
	}
	if afterReplace != nil {
		if err := afterReplace(newSize); err != nil {
			rollbackErr := rollback()
			if rollbackErr == nil {
				cleanupBackups()
				return result, fmt.Errorf("usage: update rollup after prune: %w", err)
			}
			return result, fmt.Errorf("usage: update rollup after prune: %w (rollback failed: %v)", err, rollbackErr)
		}
	}
	cleanupBackups()

	finished := time.Now()
	result.Skipped = false
	result.Pruned = removedCount
	result.Removed = removedCount
	result.Kept = keptCount
	result.Total = totalRows
	result.Archive = archivePath
	result.StartedAt = started.Format(time.RFC3339)
	result.FinishedAt = finished.Format(time.RFC3339)
	result.DurationMS = finished.Sub(started).Milliseconds()
	return result, nil
}

func pruneRowExpired(row Row, cutoff float64) bool {
	at, ok := RowAt(row)
	return ok && at < cutoff
}

func addPruneAggregate(aggregates map[pruneAggregateKey]*pruneAggregate, row Row, realm string) {
	at, _ := RowAt(row)
	hourStart := time.Unix(int64(at), 0).UTC().Truncate(time.Hour).Unix()
	model := rowModelKey(row)
	if model == "" {
		model = RowModel(row)
	}
	key := pruneAggregateKey{
		hourStart: hourStart,
		realm:     realm,
		model:     model,
		account:   RowAccount(row),
		key:       RowKey(row),
	}
	aggregate := aggregates[key]
	if aggregate == nil {
		aggregate = &pruneAggregate{
			hourStart: key.hourStart,
			realm:     key.realm,
			model:     key.model,
			account:   key.account,
			key:       key.key,
		}
		aggregates[key] = aggregate
	}
	if RowOutcome(row) == "completed" {
		aggregate.requests++
	} else {
		aggregate.errors++
	}
	aggregate.promptTokens += intNumber(row, "prompt_tokens")
	aggregate.completionTokens += intNumber(row, "completion_tokens")
	aggregate.reasoningTokens += intNumber(row, "reasoning_tokens")
	aggregate.cachedTokens += intNumber(row, "cached_tokens")
	aggregate.totalTokens += intNumber(row, "total_tokens")
	aggregate.credit += number(row, "credit")
}

func (s *Store) runPruneStage(stage string) error {
	if s != nil && s.pruneStage != nil {
		return s.pruneStage(stage)
	}
	return nil
}

func (s *Store) renameFile(oldPath, newPath string) error {
	if s != nil && s.pruneRename != nil {
		return s.pruneRename(oldPath, newPath)
	}
	return os.Rename(oldPath, newPath)
}

func sortedPruneAggregateKeys(aggregates map[pruneAggregateKey]*pruneAggregate) []pruneAggregateKey {
	keys := make([]pruneAggregateKey, 0, len(aggregates))
	for key := range aggregates {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		left, right := keys[i], keys[j]
		if left.hourStart != right.hourStart {
			return left.hourStart < right.hourStart
		}
		if left.realm != right.realm {
			return left.realm < right.realm
		}
		if left.model != right.model {
			return left.model < right.model
		}
		if left.account != right.account {
			return left.account < right.account
		}
		return left.key < right.key
	})
	return keys
}

// buildPrunedArchiveTemp builds the complete next archive (existing members
// plus one new gzip member) in a temp file. The live archive is only replaced
// after this succeeds and the ledger rename is about to be committed.
func (s *Store) buildPrunedArchiveTemp(archivePath string, aggregates map[pruneAggregateKey]*pruneAggregate) (string, error) {
	mode := os.FileMode(0o644)
	var existing *os.File
	info, err := os.Stat(archivePath)
	if err == nil {
		if info.IsDir() {
			return "", fmt.Errorf("%s is a directory", archivePath)
		}
		mode = info.Mode().Perm()
		existing, err = os.Open(archivePath)
		if err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	dir := filepath.Dir(archivePath)
	temp, err := os.CreateTemp(dir, ".usage-prune-archive-*")
	if err != nil {
		if existing != nil {
			_ = existing.Close()
		}
		return "", err
	}
	tempName := temp.Name()
	cleanup := func() {
		_ = temp.Close()
		_ = os.Remove(tempName)
	}
	if err := temp.Chmod(mode); err != nil {
		if existing != nil {
			_ = existing.Close()
		}
		cleanup()
		return "", err
	}
	if existing != nil {
		_, copyErr := io.Copy(temp, existing)
		closeErr := existing.Close()
		if copyErr != nil {
			cleanup()
			return "", copyErr
		}
		if closeErr != nil {
			cleanup()
			return "", closeErr
		}
	}
	if err := s.runPruneStage("archive_write"); err != nil {
		cleanup()
		return "", err
	}
	gz := gzip.NewWriter(temp)
	encoder := json.NewEncoder(gz)
	encoder.SetEscapeHTML(false)
	var writeErr error
	for _, key := range sortedPruneAggregateKeys(aggregates) {
		aggregate := aggregates[key]
		record := pruneAggregateRecord{
			HourStart:        aggregate.hourStart,
			Hour:             time.Unix(aggregate.hourStart, 0).Local().Format("2006-01-02T15:00:00"),
			Realm:            aggregate.realm,
			Model:            aggregate.model,
			Account:          aggregate.account,
			Key:              aggregate.key,
			Count:            aggregate.requests + aggregate.errors,
			Requests:         aggregate.requests,
			Errors:           aggregate.errors,
			PromptTokens:     aggregate.promptTokens,
			CompletionTokens: aggregate.completionTokens,
			ReasoningTokens:  aggregate.reasoningTokens,
			CachedTokens:     aggregate.cachedTokens,
			TotalTokens:      aggregate.totalTokens,
			Credit:           aggregate.credit,
		}
		if err := encoder.Encode(record); err != nil {
			writeErr = err
			break
		}
	}
	closeGzipErr := gz.Close()
	syncErr := temp.Sync()
	closeTempErr := temp.Close()
	if writeErr != nil {
		_ = os.Remove(tempName)
		return "", writeErr
	}
	if closeGzipErr != nil {
		_ = os.Remove(tempName)
		return "", closeGzipErr
	}
	if syncErr != nil {
		_ = os.Remove(tempName)
		return "", syncErr
	}
	if closeTempErr != nil {
		_ = os.Remove(tempName)
		return "", closeTempErr
	}
	return tempName, nil
}

// backupExistingFile keeps the old inode alive (hard link, copy fallback) so
// the ledger/archive can be rolled back if the post-rename rollup re-anchor
// fails. A missing file returns "" with no error.
func backupExistingFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a directory", path)
	}
	dir := filepath.Dir(path)
	placeholder, err := os.CreateTemp(dir, ".usage-prune-backup-*")
	if err != nil {
		return "", err
	}
	name := placeholder.Name()
	if err := placeholder.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	if err := os.Remove(name); err != nil {
		return "", err
	}
	if err := os.Link(path, name); err == nil {
		return name, nil
	}
	src, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer src.Close()
	dst, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(dst, src)
	syncErr := dst.Sync()
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(name)
		return "", copyErr
	}
	if syncErr != nil {
		_ = os.Remove(name)
		return "", syncErr
	}
	if closeErr != nil {
		_ = os.Remove(name)
		return "", closeErr
	}
	return name, nil
}
