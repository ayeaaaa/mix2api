package usage

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecentMaxRowsConfigurableAndUnlimited(t *testing.T) {
	store := newTestStore(t)
	rows := make([]map[string]any, 0, 5)
	for index := 0; index < 5; index++ {
		rows = append(rows, map[string]any{
			"id":    index + 1,
			"at":    index + 1,
			"model": "m",
			"realm": "intl",
		})
	}
	writeUsageRows(t, store.Paths.Log, rows)

	// Legacy callers without a configured cap keep the v1 1000-row page cap.
	page, err := store.Recent(RecentOptions{Limit: 5000, Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if page.Limit != 1000 || page.RecentMaxRows != 1000 {
		t.Fatalf("default recent metadata = %+v", page)
	}

	service := &Service{Store: store}
	service.RecentMaxRowsFunc = func() int { return 2 }
	page, err = service.Recent(context.Background(), RecentOptions{Limit: 10, Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if page.Limit != 2 || page.RecentMaxRows != 2 || page.Total != 5 || page.TotalPages != 3 {
		t.Fatalf("configured recent metadata = %+v", page)
	}
	if len(page.Rows) != 2 {
		t.Fatalf("configured rows = %d, want 2", len(page.Rows))
	}

	// 0 disables the configured cap and allows pages above the old 1000 limit.
	service.RecentMaxRowsFunc = func() int { return 0 }
	page, err = service.Recent(context.Background(), RecentOptions{Limit: 5000, Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if page.Limit != 5000 || page.RecentMaxRows != 0 || page.Total != 5 {
		t.Fatalf("unlimited recent metadata = %+v", page)
	}
	if len(page.Rows) != 5 {
		t.Fatalf("unlimited rows = %d, want 5", len(page.Rows))
	}
}

func TestPruneNoopDefaultsLeaveLedgerUntouched(t *testing.T) {
	env := newTestEnv(t, []map[string]any{
		row(float64(time.Now().Add(-72*time.Hour).Unix()), "m", "intl", "a", 10, 2, map[string]any{"id": "old"}),
	})
	before := readFile(t, env.Paths.Log)

	result, err := env.Store.Prune(PruneOptions{Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Skipped || result.Pruned != 0 || result.Removed != 0 {
		t.Fatalf("noop result = %+v", result)
	}
	if got := readFile(t, env.Paths.Log); !bytes.Equal(got, before) {
		t.Fatalf("noop prune changed ledger:\nbefore=%s\nafter=%s", before, got)
	}
	if _, err := os.Stat(PrunedLogPath(env.Paths.Log)); !os.IsNotExist(err) {
		t.Fatalf("noop prune created archive: %v", err)
	}
}

func TestPruneRetentionDaysAggregatesGzipAndPreservesRollup(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 34, 0, 0, time.Local)
	oldHour := now.Add(-72 * time.Hour).Truncate(time.Hour)
	rows := []map[string]any{
		row(float64(oldHour.Add(5*time.Minute).Unix()), "m", "intl", "acct-a", 100, 10, map[string]any{
			"id": "old-1", "key": "k1", "outcome": "completed", "reasoning_tokens": 1,
			"cached_tokens": 2, "credit": 1.5,
		}),
		row(float64(oldHour.Add(45*time.Minute).Unix()), "m", "intl", "acct-a", 50, 5, map[string]any{
			"id": "old-2", "key": "k1", "outcome": "failed", "error": true, "credit": 0.5,
		}),
		row(float64(now.Add(-10*time.Minute).Unix()), "m", "intl", "acct-a", 7, 3, map[string]any{
			"id": "recent", "key": "k1", "outcome": "completed", "credit": 0.25,
		}),
	}
	env := newTestEnv(t, rows)
	env.Now = now
	t.Setenv("WB_USAGE_CACHE", "0")
	service := env.service()
	service.Rollup = NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = service.Rollup.Close() })

	before, err := service.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	beforeWindow := mustMap(t, mustMap(t, before["summary"])["window"])
	if mustNumber(t, beforeWindow["requests"]) != 2 || mustNumber(t, beforeWindow["total_tokens"]) != 175 {
		t.Fatalf("before analytics = %+v", beforeWindow)
	}

	result, err := service.Prune(context.Background(), RetentionSettings{Days: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.Skipped || result.Pruned != 2 || result.Removed != 2 || result.Kept != 1 || result.Total != 3 {
		t.Fatalf("prune result = %+v", result)
	}
	if result.Archive != PrunedLogPath(env.Paths.Log) {
		t.Fatalf("archive = %q", result.Archive)
	}
	remaining, err := env.Store.ReadRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0]["id"] != "recent" {
		t.Fatalf("remaining rows = %#v", remaining)
	}

	archiveData, err := os.ReadFile(PrunedLogPath(env.Paths.Log))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(archiveData))
	if err != nil {
		t.Fatalf("gzip open: %v", err)
	}
	archiveBody, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("gzip read: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(archiveBody)), "\n")
	if len(lines) != 1 {
		t.Fatalf("aggregate lines = %d: %s", len(lines), archiveBody)
	}
	var aggregate map[string]any
	decoder := json.NewDecoder(strings.NewReader(lines[0]))
	decoder.UseNumber()
	if err := decoder.Decode(&aggregate); err != nil {
		t.Fatal(err)
	}
	checks := map[string]any{
		"hour_start":        oldHour.Unix(),
		"realm":             "intl",
		"model":             "m",
		"account":           "acct-a",
		"key":               "k1",
		"count":             int64(2),
		"requests":          int64(1),
		"errors":            int64(1),
		"prompt_tokens":     int64(150),
		"completion_tokens": int64(15),
		"reasoning_tokens":  int64(1),
		"cached_tokens":     int64(2),
		"total_tokens":      int64(165),
	}
	for key, want := range checks {
		got := aggregate[key]
		if number, ok := got.(json.Number); ok {
			if number.String() != formatNumber(want) {
				t.Fatalf("aggregate[%s] = %v, want %v", key, got, want)
			}
		} else if got != want {
			t.Fatalf("aggregate[%s] = %#v, want %#v", key, got, want)
		}
	}
	if credit, _ := numericValue(aggregate["credit"]); credit != 2.0 {
		t.Fatalf("aggregate credit = %v, want 2.0", aggregate["credit"])
	}

	// Rollup history is preserved after the log is replaced.
	after, err := service.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	afterWindow := mustMap(t, mustMap(t, after["summary"])["window"])
	if mustNumber(t, afterWindow["requests"]) != 2 || mustNumber(t, afterWindow["total_tokens"]) != 175 {
		t.Fatalf("after analytics lost history = %+v", afterWindow)
	}
	if _, err := os.Stat(filepath.Join(env.Usage, rollupName)); err != nil {
		t.Fatalf("rollup file removed: %v", err)
	}

	// Appending another old row and pruning again appends a new gzip member.
	if err := env.Store.Append(row(float64(oldHour.Add(30*time.Minute).Unix()), "m", "intl", "acct-a", 1, 1, map[string]any{
		"id": "old-3", "key": "k1", "outcome": "completed",
	})); err != nil {
		t.Fatal(err)
	}
	result, err = service.Prune(context.Background(), RetentionSettings{Days: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.Pruned != 1 {
		t.Fatalf("second prune result = %+v", result)
	}
	archiveData, err = os.ReadFile(PrunedLogPath(env.Paths.Log))
	if err != nil {
		t.Fatal(err)
	}
	reader, err = gzip.NewReader(bytes.NewReader(archiveData))
	if err != nil {
		t.Fatalf("second gzip open: %v", err)
	}
	archiveBody, err = io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	if got := len(strings.Split(strings.TrimSpace(string(archiveBody)), "\n")); got != 2 {
		t.Fatalf("appended gzip lines = %d: %s", got, archiveBody)
	}
}

func TestPruneRetentionMaxRowsKeepsNewest(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	rows := make([]map[string]any, 0, 5)
	for index := 0; index < 5; index++ {
		rows = append(rows, row(float64(now.Add(-time.Duration(5-index)*time.Minute).Unix()), "m", "intl", "a", int64(10+index), 1, map[string]any{
			"id": "r" + string(rune('1'+index)), "key": "k1",
		}))
	}
	env := newTestEnv(t, rows)
	env.Now = now
	result, err := env.Store.Prune(PruneOptions{
		RetentionSettings: RetentionSettings{MaxRows: 2},
		Now:               now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Skipped || result.Pruned != 3 || result.Kept != 2 || result.Total != 5 {
		t.Fatalf("max rows prune result = %+v", result)
	}
	remaining, err := env.Store.ReadRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 2 || remaining[0]["id"] != "r4" || remaining[1]["id"] != "r5" {
		t.Fatalf("remaining rows = %#v", remaining)
	}
}

func TestPruneFailureLeavesOriginalLedgerIntact(t *testing.T) {
	env := newTestEnv(t, []map[string]any{
		row(float64(time.Now().Add(-72*time.Hour).Unix()), "m", "intl", "a", 10, 2, map[string]any{"id": "old"}),
		row(float64(time.Now().Unix()), "m", "intl", "a", 5, 1, map[string]any{"id": "new"}),
	})
	before := readFile(t, env.Paths.Log)
	archivePath := PrunedLogPath(env.Paths.Log)
	if err := os.MkdirAll(archivePath, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := env.Store.Prune(PruneOptions{
		RetentionSettings: RetentionSettings{Days: 1},
		Now:               time.Now(),
	})
	if err == nil {
		t.Fatal("prune succeeded despite archive path being a directory")
	}
	if got := readFile(t, env.Paths.Log); !bytes.Equal(got, before) {
		t.Fatalf("failed prune changed ledger:\nbefore=%s\nafter=%s", before, got)
	}
	entries, err := os.ReadDir(env.Usage)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".usage-prune-") {
			t.Fatalf("failed prune left temp file %s", entry.Name())
		}
	}
}

func TestPruneRejectsConcurrentRun(t *testing.T) {
	env := newTestEnv(t, []map[string]any{
		row(float64(time.Now().Add(-72*time.Hour).Unix()), "m", "intl", "a", 10, 2, map[string]any{"id": "old"}),
	})
	pruneMu.Lock()
	_, err := env.Store.Prune(PruneOptions{
		RetentionSettings: RetentionSettings{Days: 1},
		Now:               time.Now(),
	})
	pruneMu.Unlock()
	if !errors.Is(err, ErrPruneBusy) {
		t.Fatalf("concurrent prune err = %v, want ErrPruneBusy", err)
	}
}

func TestRetentionJobChecksEverySixHoursWithLiveSettings(t *testing.T) {
	base := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	env := newTestEnv(t, []map[string]any{
		row(float64(base.Add(-72*time.Hour).Unix()), "m", "intl", "a", 10, 2, map[string]any{"id": "old"}),
		row(float64(base.Unix()), "m", "intl", "a", 5, 1, map[string]any{"id": "new"}),
	})
	clock := base
	service := env.service()
	service.Now = func() time.Time { return clock }
	days := 1
	job := NewRetentionJob(service, func() RetentionSettings {
		return RetentionSettings{Days: days}
	}, nil)
	job.Now = func() time.Time { return clock }

	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := env.Store.ReadRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["id"] != "new" {
		t.Fatalf("first job run rows = %#v", rows)
	}

	if err := env.Store.Append(row(float64(base.Add(-72*time.Hour).Unix()), "m", "intl", "a", 9, 1, map[string]any{"id": "old-2"})); err != nil {
		t.Fatal(err)
	}
	clock = base.Add(time.Hour)
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, _ = env.Store.ReadRows()
	if len(rows) != 2 {
		t.Fatalf("job pruned before six hours elapsed: %#v", rows)
	}

	clock = base.Add(RetentionCheckInterval + time.Second)
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, _ = env.Store.ReadRows()
	if len(rows) != 1 || rows[0]["id"] != "new" {
		t.Fatalf("second job run rows = %#v", rows)
	}

	// Disabled live settings must stop pruning even when the interval elapses.
	days = 0
	if err := env.Store.Append(row(float64(base.Add(-72*time.Hour).Unix()), "m", "intl", "a", 8, 1, map[string]any{"id": "old-3"})); err != nil {
		t.Fatal(err)
	}
	clock = base.Add(2*RetentionCheckInterval + time.Second)
	if err := job.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, _ = env.Store.ReadRows()
	if len(rows) != 2 {
		t.Fatalf("disabled live settings still pruned: %#v", rows)
	}
}

func TestPruneCancellationBeforeRenameLeavesLedgerAndArchiveUntouched(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	env := newTestEnv(t, []map[string]any{
		row(float64(now.Add(-72*time.Hour).Unix()), "m", "intl", "a", 10, 2, map[string]any{"id": "old"}),
		row(float64(now.Unix()), "m", "intl", "a", 5, 1, map[string]any{"id": "new"}),
	})
	env.Now = now
	before := readFile(t, env.Paths.Log)
	ctx, cancel := context.WithCancel(context.Background())
	env.Store.pruneStage = func(stage string) error {
		if stage == "before_publish" {
			cancel()
		}
		return nil
	}
	_, err := env.service().Prune(ctx, RetentionSettings{Days: 1})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("prune err = %v, want context.Canceled", err)
	}
	if got := readFile(t, env.Paths.Log); !bytes.Equal(got, before) {
		t.Fatalf("canceled prune changed ledger:\nbefore=%s\nafter=%s", before, got)
	}
	if _, err := os.Stat(PrunedLogPath(env.Paths.Log)); !os.IsNotExist(err) {
		t.Fatalf("canceled prune created archive: %v", err)
	}
	assertNoPruneTempFiles(t, env.Usage)
}

func TestPruneCancellationAfterRenameStillReanchorsRollup(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	env := newTestEnv(t, []map[string]any{
		row(float64(now.Add(-72*time.Hour).Unix()), "m", "intl", "a", 100, 10, map[string]any{"id": "old"}),
		row(float64(now.Add(-10*time.Minute).Unix()), "m", "intl", "a", 7, 3, map[string]any{"id": "new"}),
	})
	env.Now = now
	service := env.service()
	service.Rollup = NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = service.Rollup.Close() })

	before, err := service.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	beforeWindow := mustMap(t, mustMap(t, before["summary"])["window"])
	if mustNumber(t, beforeWindow["requests"]) != 2 || mustNumber(t, beforeWindow["total_tokens"]) != 120 {
		t.Fatalf("before analytics = %+v", beforeWindow)
	}

	ctx, cancel := context.WithCancel(context.Background())
	env.Store.pruneStage = func(stage string) error {
		if stage == "after_rename" {
			cancel()
		}
		return nil
	}
	result, err := service.Prune(ctx, RetentionSettings{Days: 1})
	if err != nil {
		t.Fatalf("prune with canceled request context after rename failed: %v", err)
	}
	if !result.OK || result.Pruned != 1 {
		t.Fatalf("prune result = %+v", result)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("request context was not canceled: %v", ctx.Err())
	}
	after, err := service.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	afterWindow := mustMap(t, mustMap(t, after["summary"])["window"])
	if mustNumber(t, afterWindow["requests"]) != 2 || mustNumber(t, afterWindow["total_tokens"]) != 120 {
		t.Fatalf("post-rename cancellation lost rollup history = %+v", afterWindow)
	}
}

func TestPruneProcessStopAfterLedgerRenameKeepsRollupHistory(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	env := newTestEnv(t, []map[string]any{
		row(float64(now.Add(-72*time.Hour).Unix()), "m", "intl", "a", 100, 10, map[string]any{"id": "old"}),
		row(float64(now.Add(-10*time.Minute).Unix()), "m", "intl", "a", 7, 3, map[string]any{"id": "new"}),
	})
	env.Now = now
	t.Setenv("WB_USAGE_CACHE", "0")
	service := env.service()
	service.Rollup = NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = service.Rollup.Close() })

	before, err := service.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	beforeWindow := mustMap(t, mustMap(t, before["summary"])["window"])
	if mustNumber(t, beforeWindow["requests"]) != 2 || mustNumber(t, beforeWindow["total_tokens"]) != 120 {
		t.Fatalf("before analytics = %+v", beforeWindow)
	}

	stopped := false
	env.Store.pruneStage = func(stage string) error {
		if stage == "after_rename" {
			stopped = true
			panic(simulatedPruneStop{})
		}
		return nil
	}
	func() {
		defer func() {
			value := recover()
			if value == nil {
				return
			}
			if _, ok := value.(simulatedPruneStop); !ok {
				panic(value)
			}
		}()
		_, _ = service.Prune(context.Background(), RetentionSettings{Days: 1})
	}()
	if !stopped {
		t.Fatal("prune never reached the after-rename stage")
	}
	rows, err := env.Store.ReadRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["id"] != "new" {
		t.Fatalf("ledger after simulated stop = %#v, want only new row", rows)
	}
	if _, err := os.Stat(PrunedLogPath(env.Paths.Log)); err != nil {
		t.Fatalf("archive after simulated stop: %v", err)
	}

	// A new row appended after the crash must be folded once on top of the
	// preserved history, not trigger a full rebuild that drops pruned rows.
	if err := env.Store.Append(row(float64(now.Add(-5*time.Minute).Unix()), "m", "intl", "a", 3, 1, map[string]any{"id": "after-crash"})); err != nil {
		t.Fatal(err)
	}
	if err := service.Rollup.Close(); err != nil {
		t.Fatal(err)
	}

	restarted := env.service()
	restarted.Rollup = NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = restarted.Rollup.Close() })
	after, err := restarted.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	afterWindow := mustMap(t, mustMap(t, after["summary"])["window"])
	if mustNumber(t, afterWindow["requests"]) != 3 || mustNumber(t, afterWindow["total_tokens"]) != 124 {
		t.Fatalf("post-crash analytics lost rollup history or double counted: %+v", afterWindow)
	}
}

func TestPruneProcessStopWithEmptyRewrittenLedgerKeepsRollupHistory(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	env := newTestEnv(t, []map[string]any{
		row(float64(now.Add(-72*time.Hour).Unix()), "m", "intl", "a", 100, 10, map[string]any{"id": "old"}),
	})
	env.Now = now
	t.Setenv("WB_USAGE_CACHE", "0")
	service := env.service()
	service.Rollup = NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = service.Rollup.Close() })

	before, err := service.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	beforeWindow := mustMap(t, mustMap(t, before["summary"])["window"])
	if mustNumber(t, beforeWindow["requests"]) != 1 || mustNumber(t, beforeWindow["total_tokens"]) != 110 {
		t.Fatalf("before analytics = %+v", beforeWindow)
	}

	env.Store.pruneStage = func(stage string) error {
		if stage == "after_rename" {
			panic(simulatedPruneStop{})
		}
		return nil
	}
	func() {
		defer func() {
			value := recover()
			if value == nil {
				return
			}
			if _, ok := value.(simulatedPruneStop); !ok {
				panic(value)
			}
		}()
		_, _ = service.Prune(context.Background(), RetentionSettings{Days: 1})
	}()
	rows, err := env.Store.ReadRows()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("ledger after simulated empty prune = %#v", rows)
	}
	if err := env.Store.Append(row(float64(now.Add(-5*time.Minute).Unix()), "m", "intl", "a", 3, 1, map[string]any{"id": "after-crash"})); err != nil {
		t.Fatal(err)
	}
	if err := service.Rollup.Close(); err != nil {
		t.Fatal(err)
	}

	restarted := env.service()
	restarted.Rollup = NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = restarted.Rollup.Close() })
	after, err := restarted.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	afterWindow := mustMap(t, mustMap(t, after["summary"])["window"])
	if mustNumber(t, afterWindow["requests"]) != 2 || mustNumber(t, afterWindow["total_tokens"]) != 114 {
		t.Fatalf("post-crash empty-ledger analytics lost history or double counted: %+v", afterWindow)
	}
}

type simulatedPruneStop struct{}

func TestPruneRollupReanchorFailureRestoresLedgerAndPreservesRollup(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	env := newTestEnv(t, []map[string]any{
		row(float64(now.Add(-72*time.Hour).Unix()), "m", "intl", "a", 100, 10, map[string]any{"id": "old"}),
		row(float64(now.Add(-10*time.Minute).Unix()), "m", "intl", "a", 7, 3, map[string]any{"id": "new"}),
	})
	env.Now = now
	service := env.service()
	service.Rollup = NewRollup(env.Usage, env.Pricing)
	t.Cleanup(func() { _ = service.Rollup.Close() })

	beforeLog := readFile(t, env.Paths.Log)
	before, err := service.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	beforeWindow := mustMap(t, mustMap(t, before["summary"])["window"])

	service.Rollup.resetHook = func() error { return errors.New("reset failed") }
	_, err = service.Prune(context.Background(), RetentionSettings{Days: 1})
	if err == nil {
		t.Fatal("prune succeeded despite rollup re-anchor failure")
	}
	if got := readFile(t, env.Paths.Log); !bytes.Equal(got, beforeLog) {
		t.Fatalf("rollup failure did not restore ledger:\nbefore=%s\nafter=%s", beforeLog, got)
	}
	if _, err := os.Stat(PrunedLogPath(env.Paths.Log)); !os.IsNotExist(err) {
		t.Fatalf("rollup failure left a new archive: %v", err)
	}
	assertNoPruneTempFiles(t, env.Usage)

	service.resultCache = map[string]cachedResult{}
	after, err := service.Analytics(context.Background(), AnalyticsOptions{Realm: "all"})
	if err != nil {
		t.Fatal(err)
	}
	afterWindow := mustMap(t, mustMap(t, after["summary"])["window"])
	if mustNumber(t, afterWindow["requests"]) != mustNumber(t, beforeWindow["requests"]) ||
		mustNumber(t, afterWindow["total_tokens"]) != mustNumber(t, beforeWindow["total_tokens"]) {
		t.Fatalf("rollup history changed after failed prune: before=%+v after=%+v", beforeWindow, afterWindow)
	}
}

func TestPruneArchiveWriteFailurePreservesExistingArchive(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	oldHour := now.Add(-72 * time.Hour).Truncate(time.Hour)
	env := newTestEnv(t, []map[string]any{
		row(float64(oldHour.Add(5*time.Minute).Unix()), "m", "intl", "a", 10, 2, map[string]any{"id": "old-1", "key": "k1"}),
		row(float64(now.Unix()), "m", "intl", "a", 5, 1, map[string]any{"id": "new", "key": "k1"}),
	})
	env.Now = now
	service := env.service()
	if _, err := service.Prune(context.Background(), RetentionSettings{Days: 1}); err != nil {
		t.Fatal(err)
	}
	archivePath := PrunedLogPath(env.Paths.Log)
	oldArchive := readFile(t, archivePath)
	if err := env.Store.Append(row(float64(oldHour.Add(30*time.Minute).Unix()), "m", "intl", "a", 7, 1, map[string]any{"id": "old-2", "key": "k1"})); err != nil {
		t.Fatal(err)
	}
	ledgerBefore := readFile(t, env.Paths.Log)

	env.Store.pruneStage = func(stage string) error {
		if stage == "archive_write" {
			return errors.New("disk full")
		}
		return nil
	}
	_, err := service.Prune(context.Background(), RetentionSettings{Days: 1})
	if err == nil {
		t.Fatal("prune succeeded despite archive write failure")
	}
	if got := readFile(t, env.Paths.Log); !bytes.Equal(got, ledgerBefore) {
		t.Fatalf("archive failure changed ledger:\nbefore=%s\nafter=%s", ledgerBefore, got)
	}
	if got := readFile(t, archivePath); !bytes.Equal(got, oldArchive) {
		t.Fatalf("archive failure corrupted existing archive")
	}
	if got := gzipArchiveLines(t, archivePath); got != 1 {
		t.Fatalf("old archive lines = %d, want 1", got)
	}
	assertNoPruneTempFiles(t, env.Usage)
}

func TestPruneLedgerRenameFailureRestoresArchiveWithoutDuplicates(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)
	oldHour := now.Add(-72 * time.Hour).Truncate(time.Hour)
	env := newTestEnv(t, []map[string]any{
		row(float64(oldHour.Add(5*time.Minute).Unix()), "m", "intl", "a", 10, 2, map[string]any{"id": "old-1", "key": "k1"}),
		row(float64(now.Unix()), "m", "intl", "a", 5, 1, map[string]any{"id": "new", "key": "k1"}),
	})
	env.Now = now
	service := env.service()
	if _, err := service.Prune(context.Background(), RetentionSettings{Days: 1}); err != nil {
		t.Fatal(err)
	}
	archivePath := PrunedLogPath(env.Paths.Log)
	oldArchive := readFile(t, archivePath)
	if err := env.Store.Append(row(float64(oldHour.Add(30*time.Minute).Unix()), "m", "intl", "a", 7, 1, map[string]any{"id": "old-2", "key": "k1"})); err != nil {
		t.Fatal(err)
	}
	ledgerBefore := readFile(t, env.Paths.Log)

	env.Store.pruneRename = func(oldPath, newPath string) error {
		if newPath == env.Paths.Log {
			return errors.New("ledger rename failed")
		}
		return os.Rename(oldPath, newPath)
	}
	_, err := service.Prune(context.Background(), RetentionSettings{Days: 1})
	if err == nil {
		t.Fatal("prune succeeded despite ledger rename failure")
	}
	if got := readFile(t, env.Paths.Log); !bytes.Equal(got, ledgerBefore) {
		t.Fatalf("ledger rename failure changed ledger:\nbefore=%s\nafter=%s", ledgerBefore, got)
	}
	if got := readFile(t, archivePath); !bytes.Equal(got, oldArchive) {
		t.Fatalf("ledger rename failure did not restore previous archive")
	}
	if got := gzipArchiveLines(t, archivePath); got != 1 {
		t.Fatalf("archive has %d lines after failed rename, want 1 (no duplicate)", got)
	}
	assertNoPruneTempFiles(t, env.Usage)
}

func assertNoPruneTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".usage-prune-") {
			t.Fatalf("prune left temp/backup file %s", entry.Name())
		}
	}
}

func gzipArchiveLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip open: %v", err)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("gzip read: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return len(strings.Split(strings.TrimSpace(string(body)), "\n"))
}

func formatNumber(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}
