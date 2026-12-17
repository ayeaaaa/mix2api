package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/config"
	"github.com/ayeaaaa/mix2api-v2/internal/core/scheduler"
)

type jobsFixture struct {
	intl   *Provider
	cn     *Provider
	store  *config.Store
	dir    string
	fake   *taskTestUpstream
	now    time.Time
	nowPtr *time.Time
}

func newJobsFixture(t *testing.T) *jobsFixture {
	t.Helper()
	dir := t.TempDir()
	store := config.New(filepath.Join(dir, "settings.json"))
	intl, err := New(realmIntl, store)
	if err != nil {
		t.Fatalf("New(intl): %v", err)
	}
	cn, err := New(realmCN, store)
	if err != nil {
		t.Fatalf("New(cn): %v", err)
	}
	intl.SetTwin(cn)
	cn.SetTwin(intl)

	fake, server := newTaskTestUpstream(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case creditsCheckinPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"today_checked_in": false,
				"streak_days":      1,
			}}
		case creditsSummaryPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"IsPaidUser": false,
				"Packages":   []any{},
			}}
		case "/v2/billing/meter/daily-checkin":
			return http.StatusOK, map[string]any{"code": 0, "msg": "签到成功", "data": map[string]any{}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	})
	for _, provider := range []*Provider{intl, cn} {
		provider.tasksChatBaseURL = server.URL
		provider.tasksBillingBaseURL = server.URL
		provider.tasksWebBaseURL = server.URL
		provider.creditsBillingBaseURL = server.URL
		provider.creditsCheckinBaseURL = server.URL
		provider.tasksGap = -1
		provider.tasksBackoff = -1
		provider.tasksBudget = time.Second
		provider.tasksTimeout = time.Second
		provider.tasksTurnWait = 10 * time.Millisecond
		provider.tasksPollInterval = time.Millisecond
		provider.tasksSleep = func(time.Duration) {}
	}
	now := time.Date(2026, 11, 9, 9, 0, 0, 0, time.Local)
	fixture := &jobsFixture{intl: intl, cn: cn, store: store, dir: dir, fake: fake, now: now}
	fixture.nowPtr = &fixture.now
	for _, provider := range []*Provider{intl, cn} {
		provider.jobsNow = func() time.Time { return fixture.now }
	}
	return fixture
}

func (f *jobsFixture) setNow(value time.Time) {
	f.now = value
}

func (f *jobsFixture) addTaskAccount(t *testing.T, uid string, enabled, tasks bool, restricted bool) *Account {
	t.Helper()
	auth := Auth{
		UID:             uid,
		Nickname:        "Nick " + uid,
		Realm:           realmCN,
		Domain:          "www.workbuddy.cn",
		AccessToken:     wbRouteToken(t, uid, realmCN),
		RefreshToken:    "refresh-" + uid,
		Platform:        "CLI",
		Source:          sourceOAuth,
		Enabled:         enabled,
		EnabledSet:      true,
		TasksEnabled:    tasks,
		TasksEnabledSet: true,
	}
	if restricted {
		auth.Extra = map[string]json.RawMessage{
			"restrictedUntil": json.RawMessage("4102444800"),
		}
	}
	account, err := f.cn.Pool().Add(auth)
	if err != nil {
		t.Fatalf("add task account %s: %v", uid, err)
	}
	return account
}

func (f *jobsFixture) addIntlTaskAccount(t *testing.T, uid string, enabled, tasks bool) *Account {
	t.Helper()
	auth := Auth{
		UID: uid, Nickname: "Nick " + uid, Realm: realmIntl, Domain: "www.workbuddy.ai",
		AccessToken: wbRouteToken(t, uid, realmIntl), RefreshToken: "refresh-" + uid,
		Platform: "CLI", Source: sourceOAuth, Enabled: enabled, EnabledSet: true,
		TasksEnabled: tasks, TasksEnabledSet: true,
	}
	account, err := f.intl.Pool().Add(auth)
	if err != nil {
		t.Fatalf("add intl task account %s: %v", uid, err)
	}
	return account
}

func jobsByName(t *testing.T, provider *Provider) map[string]*scheduledJob {
	t.Helper()
	out := map[string]*scheduledJob{}
	for _, item := range provider.Jobs() {
		job, ok := item.(*scheduledJob)
		if !ok {
			t.Fatalf("job %T does not implement the workbuddy schedule helper", item)
		}
		if _, exists := out[job.Name()]; exists {
			t.Fatalf("duplicate job name %q", job.Name())
		}
		out[job.Name()] = job
	}
	return out
}

func TestJobsRegistrationTwinOwnershipAndNames(t *testing.T) {
	f := newJobsFixture(t)
	names := []string{
		"workbuddy-checkin",
		"workbuddy-intl-checkin",
		"workbuddy-daily-activity",
		"workbuddy-report-activity",
		"workbuddy-growth",
		"workbuddy-cat-travel",
		"workbuddy-streak-bonus",
		"workbuddy-keepalive",
		"workbuddy-catalog-refresh",
	}
	jobs := f.intl.Jobs()
	if len(jobs) != len(names) {
		t.Fatalf("jobs = %d, want %d: %#v", len(jobs), len(names), jobs)
	}
	seen := map[string]bool{}
	for _, item := range jobs {
		var _ scheduler.Job = item
		if seen[item.Name()] {
			t.Fatalf("duplicate job %q", item.Name())
		}
		seen[item.Name()] = true
	}
	for _, name := range names {
		if !seen[name] {
			t.Fatalf("missing job %q in %v", name, seen)
		}
	}
	if jobs := f.cn.Jobs(); len(jobs) != 0 {
		t.Fatalf("cn jobs = %d, want none (scheduler owns intl)", len(jobs))
	}
}

func TestJobsDueCatchUpAndNextRun(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-due", true, true, false)
	job := jobsByName(t, f.intl)["workbuddy-checkin"]

	f.setNow(time.Date(2026, 11, 9, 8, 59, 0, 0, time.Local))
	if job.Due(f.now) {
		t.Fatal("checkin due before its first slot")
	}
	f.setNow(time.Date(2026, 11, 9, 9, 0, 0, 0, time.Local))
	if !job.Due(f.now) {
		t.Fatal("checkin not due at 09:00")
	}
	f.setNow(time.Date(2026, 11, 9, 15, 0, 0, 0, time.Local))
	if !job.Due(f.now) {
		t.Fatal("checkin did not catch up once after the 09:00 slot")
	}
	if next := job.NextRun(f.now); next.Hour() != 21 || next.Day() != 9 {
		t.Fatalf("next run = %s, want 21:00 same day", next)
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatalf("checkin job: %v", err)
	}
	if f.fake.count(http.MethodPost, "/v2/billing/meter/daily-checkin") != 1 {
		t.Fatalf("checkin posts = %d, want 1", f.fake.count(http.MethodPost, "/v2/billing/meter/daily-checkin"))
	}
	if job.Due(f.now) {
		t.Fatal("checkin still due immediately after the catch-up run")
	}
	f.setNow(time.Date(2026, 11, 9, 21, 0, 0, 0, time.Local))
	if !job.Due(f.now) {
		t.Fatal("second checkin slot is not due")
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatalf("second checkin slot: %v", err)
	}
	if f.fake.count(http.MethodPost, "/v2/billing/meter/daily-checkin") != 1 {
		t.Fatal("second slot repeated an already-completed check-in")
	}
	if job.Due(f.now) {
		t.Fatal("checkin still due after the second slot completed")
	}
	f.setNow(time.Date(2026, 11, 10, 9, 0, 0, 0, time.Local))
	if !job.Due(f.now) {
		t.Fatal("checkin is not due on the next day")
	}
}

func TestJobsConfigurableScheduleHours(t *testing.T) {
	f := newJobsFixture(t)
	if _, err := f.store.Merge(map[string]any{
		"schedule": map[string]any{"checkin": []any{10, 22}},
	}); err != nil {
		t.Fatalf("save schedule: %v", err)
	}
	job := jobsByName(t, f.intl)["workbuddy-checkin"]
	f.setNow(time.Date(2026, 11, 9, 9, 30, 0, 0, time.Local))
	if job.Due(f.now) {
		t.Fatal("checkin ignored the configured 10/22 schedule")
	}
	f.setNow(time.Date(2026, 11, 9, 10, 0, 0, 0, time.Local))
	if !job.Due(f.now) {
		t.Fatal("checkin did not fire at configured 10:00")
	}
}

func TestJobsSkipDisabledTaskOffAndRestrictedAccounts(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-active", true, true, false)
	f.addTaskAccount(t, "cn-disabled", false, true, false)
	f.addTaskAccount(t, "cn-task-off", true, false, false)
	f.addTaskAccount(t, "cn-restricted", true, true, true)
	job := jobsByName(t, f.intl)["workbuddy-checkin"]
	report, err := job.RunForce(context.Background())
	if err != nil {
		t.Fatalf("RunForce: %v", err)
	}
	if report.Checked != 4 || report.Succeeded != 1 || report.Skipped != 3 {
		t.Fatalf("report = %+v, want four checked, only cn-active succeeded", report)
	}
	for _, uid := range []string{"cn-disabled", "cn-task-off", "cn-restricted"} {
		if f.fake.count(http.MethodPost, "/v2/billing/meter/daily-checkin") != 1 {
			t.Fatalf("ineligible accounts were not skipped before %s", uid)
		}
	}
}

func TestJobsIdempotentAndManualForce(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-idem", true, true, false)
	job := jobsByName(t, f.intl)["workbuddy-checkin"]
	f.setNow(time.Date(2026, 11, 9, 9, 5, 0, 0, time.Local))
	if err := job.Run(context.Background()); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatalf("duplicate Run: %v", err)
	}
	if got := f.fake.count(http.MethodPost, "/v2/billing/meter/daily-checkin"); got != 1 {
		t.Fatalf("checkin posts after duplicate Run = %d, want 1", got)
	}
	report, err := job.RunForce(context.Background())
	if err != nil {
		t.Fatalf("RunForce: %v", err)
	}
	if report.Succeeded != 0 || report.Skipped == 0 {
		t.Fatalf("force report = %+v, want account-level skip", report)
	}
	if got := f.fake.count(http.MethodPost, "/v2/billing/meter/daily-checkin"); got != 1 {
		t.Fatalf("manual force repeated a completed checkin: %d posts", got)
	}
}

func TestJobsPerAccountIsolation(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-a", true, true, false)
	f.addTaskAccount(t, "cn-b", true, true, false)
	var checkinPosts int
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case creditsCheckinPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"today_checked_in": false}}
		case "/v2/billing/meter/daily-checkin":
			checkinPosts++
			if checkinPosts == 1 {
				return http.StatusInternalServerError, map[string]any{"code": 500, "msg": "boom"}
			}
			return http.StatusOK, map[string]any{"code": 0, "msg": "ok"}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	}
	job := jobsByName(t, f.intl)["workbuddy-checkin"]
	report, err := job.RunForce(context.Background())
	if err == nil {
		t.Fatalf("job error = nil, want per-account failure reported")
	}
	if report.Checked != 2 || report.Succeeded != 1 || report.Failed != 1 || len(report.Errors) != 1 {
		t.Fatalf("report = %+v, want one success and one failure", report)
	}
}

func TestJobsKeepaliveCatalogNoCrashAndCtxCancel(t *testing.T) {
	f := newJobsFixture(t)
	jobs := jobsByName(t, f.intl)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, name := range []string{"workbuddy-keepalive", "workbuddy-catalog-refresh", "workbuddy-daily-activity", "workbuddy-growth", "workbuddy-cat-travel", "workbuddy-streak-bonus"} {
		result, err := jobs[name].RunForce(ctx)
		if err == nil {
			t.Fatalf("%s ignored a canceled context", name)
		}
		if result.Name != name {
			t.Fatalf("%s report name = %q", name, result.Name)
		}
	}
}

func TestJobsDailyActivityDisabledMasterSwitch(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-not-intl", true, true, false)
	if _, err := f.store.Merge(map[string]any{"daily_activity": false}); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	job := jobsByName(t, f.intl)["workbuddy-daily-activity"]
	report, err := job.RunForce(context.Background())
	if err != nil {
		t.Fatalf("daily job: %v", err)
	}
	if report.Ran || report.Checked != 0 {
		t.Fatalf("daily job ignored the master switch: %+v", report)
	}
}

func TestJobsReportActivityCN(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-report", true, true, false)
	f.addTaskAccount(t, "cn-report-restricted", true, true, true)
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case "/v2/report":
			return http.StatusOK, map[string]any{"code": 0, "msg": "ok"}
		case tasksGrowthStreakPath, tasksGrowthV2StreakPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"streak": map[string]any{"days": 3},
			}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	}
	job := jobsByName(t, f.intl)["workbuddy-report-activity"]
	report, err := job.RunForce(context.Background())
	if err != nil {
		t.Fatalf("report job: %v", err)
	}
	if report.Name != "workbuddy-report-activity" || report.Succeeded != 1 || report.Checked != 2 || report.Skipped != 1 {
		t.Fatalf("report job result = %+v", report)
	}
	if got := f.fake.count(http.MethodPost, "/v2/report"); got != 1 {
		t.Fatalf("activity report POSTs = %d, want 1", got)
	}
}

func TestJobsReportActivityIntl(t *testing.T) {
	f := newJobsFixture(t)
	f.addIntlTaskAccount(t, "intl-report", true, true)
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case "/v2/report":
			return http.StatusOK, map[string]any{"code": 0, "msg": "ok"}
		case tasksGrowthStreakPath, tasksGrowthV2StreakPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"streak": map[string]any{"days": 1},
			}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	}
	job := jobsByName(t, f.intl)["workbuddy-report-activity"]
	report, err := job.RunForce(context.Background())
	if err != nil {
		t.Fatalf("intl report job: %v", err)
	}
	if report.Name != "workbuddy-report-activity" || report.Checked != 1 || report.Succeeded != 1 || report.Skipped != 0 || report.Failed != 0 {
		t.Fatalf("intl report job result = %+v, want one successful intl report", report)
	}
	if got := f.fake.count(http.MethodPost, "/v2/report"); got != 1 {
		t.Fatalf("intl activity report POSTs = %d, want 1", got)
	}
}

func TestJobsReportActivityCNReplacesFailedDailyRow(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-report-daily", true, true, false)
	activityPath := filepath.Join(f.dir, "shared-activity.jsonl")
	f.intl.SetActivityPath(activityPath)
	f.cn.SetActivityPath(activityPath)

	reportPosts := 0
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case "/v2/report":
			reportPosts++
			if reportPosts == 1 {
				return http.StatusInternalServerError, map[string]any{"code": 500, "msg": "report down"}
			}
			return http.StatusOK, map[string]any{"code": 0, "msg": "ok"}
		case tasksGrowthStreakPath, tasksGrowthV2StreakPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"streak": map[string]any{"days": 3},
			}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	}

	job := jobsByName(t, f.intl)["workbuddy-report-activity"]
	// A same-task intl row must survive the CN report job: de-duplication is
	// scoped by uid + task + realm + day.
	f.intl.recordDailyActivity(&ActivityEvent{
		TS: f.now.Format(time.RFC3339), UID: "intl-existing", Realm: realmIntl,
		Task: taskDailyChatTask, Trigger: taskTriggerScheduler, OK: true, Message: "intl ok",
	})

	first, err := job.RunForce(context.Background())
	if err == nil {
		t.Fatal("failed report run returned no per-account error")
	}
	if first.Failed != 1 {
		t.Fatalf("first report result = %+v, want one failure", first)
	}
	rows := readActivityRowsForTest(t, activityPath)
	failed := activityRowByUID(t, rows, "cn-report-daily")
	if failed == nil {
		t.Fatalf("failed-day activity rows = %+v, want the cn failure row", rows)
	}
	if failed.OK || failed.Task != taskDailyChatTask || failed.Realm != realmCN ||
		failed.Trigger != taskTriggerScheduler || !strings.Contains(failed.Message, "HTTP 500") {
		t.Fatalf("cn failure row = %+v, want cn/scheduler/daily_chat/failed HTTP 500", failed)
	}
	if existing := activityRowByUID(t, rows, "intl-existing"); existing == nil || !existing.OK || existing.Realm != realmIntl {
		t.Fatalf("intl row was lost or changed by the CN report job: %+v", rows)
	}
	if len(rows) != 2 {
		t.Fatalf("rows after failure = %+v, want one intl row plus one cn failure", rows)
	}

	second, err := job.RunForce(context.Background())
	if err != nil {
		t.Fatalf("retry report job: %v", err)
	}
	if second.Succeeded != 1 {
		t.Fatalf("second report result = %+v, want one success", second)
	}
	rows = readActivityRowsForTest(t, activityPath)
	succeeded := activityRowByUID(t, rows, "cn-report-daily")
	if succeeded == nil {
		t.Fatalf("activity rows after failure then success = %+v, want the cn success row", rows)
	}
	if !succeeded.OK || succeeded.Task != taskDailyChatTask || succeeded.Realm != realmCN ||
		succeeded.Trigger != taskTriggerScheduler || !strings.Contains(succeeded.Message, "连续打卡 3 天") {
		t.Fatalf("cn success row = %+v, want the replacement success row", succeeded)
	}
	if existing := activityRowByUID(t, rows, "intl-existing"); existing == nil || !existing.OK || existing.Realm != realmIntl {
		t.Fatalf("intl row was lost after the CN success: %+v", rows)
	}
	if len(rows) != 2 {
		t.Fatalf("rows after failure then success = %+v, want the intl row and one cn success row", rows)
	}
}

func activityRowByUID(t *testing.T, rows []ActivityEvent, uid string) *ActivityEvent {
	t.Helper()
	for index := range rows {
		if rows[index].UID == uid {
			row := rows[index]
			return &row
		}
	}
	return nil
}

func readActivityRowsForTest(t *testing.T, path string) []ActivityEvent {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read activity history: %v", err)
	}
	rows := make([]ActivityEvent, 0)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row ActivityEvent
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("decode activity row %q: %v", line, err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestJobsDailyBusyAndRestrictedSkip(t *testing.T) {
	f := newJobsFixture(t)
	busyAccount := f.addIntlTaskAccount(t, "intl-daily-busy", true, true)
	busyAccount.taskMu.Lock()
	busyReport, err := jobsByName(t, f.intl)["workbuddy-daily-activity"].RunForce(context.Background())
	busyAccount.taskMu.Unlock()
	if err != nil {
		t.Fatalf("busy daily job: %v", err)
	}
	if busyReport.Skipped != 1 || busyReport.Failed != 0 || busyReport.Succeeded != 0 {
		t.Fatalf("busy daily accounting = %+v, want skipped", busyReport)
	}

	f2 := newJobsFixture(t)
	f2.addIntlTaskAccount(t, "intl-daily-restricted", true, true)
	f2.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		if r.URL.Path == chatPath {
			return http.StatusForbidden, map[string]any{"code": 11140, "msg": "账号存在异常行为，已被限制使用"}
		}
		return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
	}
	report, err := jobsByName(t, f2.intl)["workbuddy-daily-activity"].RunForce(context.Background())
	if err != nil {
		t.Fatalf("restricted daily job: %v", err)
	}
	if report.Skipped != 1 || report.Failed != 0 || report.Succeeded != 0 {
		t.Fatalf("restricted daily accounting = %+v, want skipped", report)
	}
}

func TestJobsBusyReportCountsSkipped(t *testing.T) {
	f := newJobsFixture(t)
	account := f.addTaskAccount(t, "cn-busy-report", true, true, false)
	account.taskMu.Lock()
	report, err := jobsByName(t, f.intl)["workbuddy-report-activity"].RunForce(context.Background())
	account.taskMu.Unlock()
	if err != nil {
		t.Fatalf("busy report job: %v", err)
	}
	if report.Skipped != 1 || report.Failed != 0 || report.Succeeded != 0 {
		t.Fatalf("busy report accounting = %+v, want skipped", report)
	}
}

func TestJobsPanicContained(t *testing.T) {
	f := newJobsFixture(t)
	job := jobsByName(t, f.intl)["workbuddy-checkin"]
	f.intl.jobsNow = func() time.Time { panic("job boom") }
	report, err := job.RunForce(context.Background())
	if err == nil {
		t.Fatal("panicking job returned nil error")
	}
	if report.Name != "workbuddy-checkin" {
		t.Fatalf("panic report = %+v", report)
	}
}

func TestJobsRunLockAndSchedulerPayload(t *testing.T) {
	f := newJobsFixture(t)
	f.intl.schedulerRunMu.Lock()
	_, err := f.intl.RunJobs(context.Background(), "workbuddy-checkin", true)
	f.intl.schedulerRunMu.Unlock()
	if !errors.Is(err, errSchedulerBusy) {
		t.Fatalf("RunJobs during a cycle err = %v, want busy", err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "model_windows.json"), []byte(`{"windows":[{"uid":"uid-window","model":"m1","reset_at":4102444800,"attempts":2,"last_result":"ok","cap":true,"cap_at":1}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "quota_scan.json"), []byte(`{"scans":[{"uid":"uid-scan","model":"m2","next_at":4102444800,"last_result":"ok","attempts":1}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	activityRow, _ := json.Marshal(ActivityEvent{
		TS: f.now.Format(time.RFC3339), UID: "uid-daily", Realm: realmIntl,
		Task: taskDailyChatTask, Trigger: taskTriggerScheduler, OK: true, Message: "ok",
	})
	if err := os.WriteFile(filepath.Join(f.dir, "activity_history.jsonl"), append(activityRow, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	status := f.intl.SchedulerStatus()
	for _, key := range []string{
		"enabled", "mode", "mode_cn", "mode_intl", "last_run_time",
		"next_run_time", "windows", "quota_scans", "daily_chat", "logs", "jobs",
	} {
		if _, exists := status[key]; !exists {
			t.Fatalf("scheduler payload missing %q: %#v", key, status)
		}
	}
	if !strings.Contains(wbRouteText(status["mode"]), "签到") || !strings.Contains(wbRouteText(status["mode_cn"]), "Token保活") {
		t.Fatalf("scheduler modes = %#v", status)
	}
	if windows, ok := status["windows"].([]map[string]any); !ok || len(windows) != 1 || wbRouteText(windows[0]["uid"]) != "uid-window" {
		t.Fatalf("scheduler windows = %#v", status["windows"])
	}
	if scans, ok := status["quota_scans"].([]map[string]any); !ok || len(scans) != 1 || wbRouteText(scans[0]["uid"]) != "uid-scan" {
		t.Fatalf("scheduler quota scans = %#v", status["quota_scans"])
	}
	daily := status["daily_chat"].(map[string]any)
	for _, key := range []string{"times", "random", "done_slots", "next_slot", "live", "budget_s", "abandoned"} {
		if _, exists := daily[key]; !exists {
			t.Fatalf("daily_chat missing %q: %#v", key, daily)
		}
	}
	if done := daily["done_slots"].([]string); len(done) != 1 || done[0] != "09:00" {
		t.Fatalf("daily_chat done_slots = %#v", daily["done_slots"])
	}
	if logs := status["logs"].([]string); len(logs) != 1 || !strings.Contains(logs[0], "daily_chat") {
		t.Fatalf("scheduler logs = %#v", logs)
	}
	f.setNow(time.Date(2026, 11, 9, 9, 1, 0, 0, time.Local))
	if _, err := f.intl.RunJobs(context.Background(), "workbuddy-checkin", true); err != nil {
		t.Fatalf("RunJobs: %v", err)
	}
	if status := f.intl.SchedulerStatus(); status["last_run_time"] == "尚未运行" {
		t.Fatalf("scheduler last_run_time not updated: %#v", status)
	}
}

func TestJobsStatusAndToggle(t *testing.T) {
	f := newJobsFixture(t)
	status := f.intl.SchedulerStatus()
	if status["enabled"] != true {
		t.Fatalf("scheduler status = %#v", status)
	}
	if jobs, ok := status["jobs"].([]map[string]any); !ok || len(jobs) == 0 {
		t.Fatalf("scheduler status has no jobs: %#v", status)
	}
	f.intl.ToggleScheduler()
	if status := f.intl.SchedulerStatus(); status["enabled"] != false {
		t.Fatalf("scheduler did not toggle off: %#v", status)
	}
}

func TestJobsCatalogCooldownCountsSkippedNotSuccess(t *testing.T) {
	f := newJobsFixture(t)
	f.addIntlTaskAccount(t, "uid-catalog", true, true)
	f.intl.catalogLastRefresh = time.Now()
	report, err := jobsByName(t, f.intl)["workbuddy-catalog-refresh"].RunForce(context.Background())
	if err != nil {
		t.Fatalf("catalog job: %v", err)
	}
	if report.Skipped != 2 || report.Succeeded != 0 || report.Failed != 0 {
		t.Fatalf("catalog cooldown accounting = %+v, want skipped", report)
	}
}

func TestJobsCheckinTimeOverride(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-time", true, true, false)
	if _, err := f.store.Merge(map[string]any{
		"schedule": map[string]any{"checkin_time": "08:45"},
	}); err != nil {
		t.Fatalf("save checkin time: %v", err)
	}
	job := jobsByName(t, f.intl)["workbuddy-checkin"]

	f.setNow(time.Date(2026, 11, 9, 8, 44, 0, 0, time.Local))
	if job.Due(f.now) {
		t.Fatal("checkin due before the explicit 08:45 time")
	}
	f.setNow(time.Date(2026, 11, 9, 8, 45, 0, 0, time.Local))
	if !job.Due(f.now) {
		t.Fatal("checkin not due at the explicit 08:45 time")
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatalf("checkin at 08:45: %v", err)
	}
	if job.Due(f.now) {
		t.Fatal("checkin repeated in the same explicit slot")
	}
	slots := f.intl.checkinSlots()
	if len(slots) != 1 || slots[0].Hour != 8 || slots[0].Minute != 45 {
		t.Fatalf("checkinSlots() = %#v, want one 08:45 slot", slots)
	}
}

func TestRoutesCheckinTimeSetting(t *testing.T) {
	f := newWBRoutesFixture(t)
	if err := f.intl.SaveSettings(context.Background(), map[string]any{
		"schedule": map[string]any{"checkin_time": "09:15"},
	}); err != nil {
		t.Fatalf("save checkin time: %v", err)
	}
	view, err := f.intl.SettingsView(context.Background())
	if err != nil {
		t.Fatalf("settings view: %v", err)
	}
	schedule, _ := view["schedule"].(map[string]any)
	if schedule["checkin_time"] != "09:15" || schedule["checkin_effective"] != "09:15" {
		t.Fatalf("schedule view = %#v", schedule)
	}
	if err := f.intl.SaveSettings(context.Background(), map[string]any{
		"schedule": map[string]any{"checkin_time": "25:00"},
	}); err == nil {
		t.Fatal("invalid checkin_time was accepted")
	}
	if err := f.intl.SaveSettings(context.Background(), map[string]any{
		"schedule": map[string]any{"checkin_time": ""},
	}); err != nil {
		t.Fatalf("clear checkin time: %v", err)
	}
	view, _ = f.intl.SettingsView(context.Background())
	schedule, _ = view["schedule"].(map[string]any)
	if schedule["checkin_time"] != "" || schedule["checkin_effective"] != "09:00/21:00" {
		t.Fatalf("cleared schedule view = %#v", schedule)
	}
}

func TestJobsCheckinRetriesAfterFailure(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-retry", true, true, false)
	if _, err := f.store.Merge(map[string]any{
		"schedule": map[string]any{"checkin_time": "08:45"},
	}); err != nil {
		t.Fatalf("save checkin time: %v", err)
	}
	checkinCalls := 0
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case tasksCheckinStatusPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"today_checked_in": false,
			}}
		case tasksCheckinPath:
			checkinCalls++
			if checkinCalls == 1 {
				return http.StatusInternalServerError, map[string]any{"code": 500, "msg": "temporary"}
			}
			return http.StatusOK, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	}
	job := jobsByName(t, f.intl)["workbuddy-checkin"]

	at := func(hour, minute int) time.Time {
		return time.Date(2026, 11, 9, hour, minute, 0, 0, time.Local)
	}
	f.setNow(at(8, 45))
	first, err := job.run(context.Background(), false)
	if err == nil || first.Failed != 1 {
		t.Fatalf("first checkin = %+v, err=%v, want one failure", first, err)
	}
	if job.Due(at(9, 14)) {
		t.Fatal("retry ran before the 30-minute interval")
	}
	if !job.Due(at(9, 15)) {
		t.Fatal("retry not due at 09:15")
	}
	if got := job.NextRun(at(9, 0)); !got.Equal(at(9, 15)) {
		t.Fatalf("NextRun(09:00) = %v, want the 09:15 retry", got)
	}

	f.setNow(at(9, 15))
	second, err := job.run(context.Background(), false)
	if err != nil || second.Failed != 0 || second.Succeeded != 1 {
		t.Fatalf("retry checkin = %+v, err=%v, want success", second, err)
	}
	if checkinCalls != 2 {
		t.Fatalf("checkin calls = %d, want 2", checkinCalls)
	}
	if job.Due(at(9, 16)) {
		t.Fatal("successful retry left a retry pending")
	}
	if !job.Due(at(8, 45).AddDate(0, 0, 1)) {
		t.Fatal("next day's checkin slot is not due")
	}
}

func TestJobsCheckinRetryIntervalSetting(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-retry-interval", true, true, false)
	if _, err := f.store.Merge(map[string]any{
		"schedule": map[string]any{
			"checkin_time":          "08:45",
			"checkin_retry_minutes": 45,
		},
	}); err != nil {
		t.Fatalf("save retry interval: %v", err)
	}
	job := jobsByName(t, f.intl)["workbuddy-checkin"]
	at := func(hour, minute int) time.Time {
		return time.Date(2026, 11, 9, hour, minute, 0, 0, time.Local)
	}
	job.state.mu.Lock()
	job.state.lastSlotKey = "2026-11-09 08:45"
	job.state.mu.Unlock()

	job.updateCheckinRetry(at(8, 45), JobRunResult{Failed: 1})
	if job.Due(at(9, 29)) {
		t.Fatal("retry ran before the 45-minute interval")
	}
	if !job.Due(at(9, 30)) {
		t.Fatal("retry not due at 08:45 + 45m")
	}
	if got := f.intl.checkinRetryMinutes(); got != 45 {
		t.Fatalf("checkinRetryMinutes() = %d, want 45", got)
	}

	if _, err := f.store.Merge(map[string]any{
		"schedule": map[string]any{"checkin_retry_minutes": 0},
	}); err != nil {
		t.Fatalf("disable retry: %v", err)
	}
	job.updateCheckinRetry(at(9, 30), JobRunResult{Failed: 1})
	if job.Due(at(9, 31)) {
		t.Fatal("retry ran with checkin_retry_minutes=0")
	}

	if _, err := f.store.Merge(map[string]any{
		"schedule": map[string]any{"checkin_retry_minutes": 999},
	}); err != nil {
		t.Fatalf("clamp retry: %v", err)
	}
	if got := f.intl.checkinRetryMinutes(); got != maxCheckinRetryMinutes {
		t.Fatalf("clamped retry = %d, want %d", got, maxCheckinRetryMinutes)
	}
}

func TestRoutesCheckinRetrySetting(t *testing.T) {
	f := newWBRoutesFixture(t)
	if err := f.intl.SaveSettings(context.Background(), map[string]any{
		"schedule": map[string]any{"checkin_retry_minutes": 45},
	}); err != nil {
		t.Fatalf("save retry interval: %v", err)
	}
	view, _ := f.intl.SettingsView(context.Background())
	schedule, _ := view["schedule"].(map[string]any)
	if schedule["checkin_retry_minutes"] != 45 {
		t.Fatalf("saved retry = %#v, want 45", schedule["checkin_retry_minutes"])
	}

	if err := f.intl.SaveSettings(context.Background(), map[string]any{
		"schedule": map[string]any{"checkin_retry_minutes": 999},
	}); err != nil {
		t.Fatalf("clamp retry: %v", err)
	}
	view, _ = f.intl.SettingsView(context.Background())
	schedule, _ = view["schedule"].(map[string]any)
	if schedule["checkin_retry_minutes"] != maxCheckinRetryMinutes {
		t.Fatalf("clamped retry = %#v, want %d", schedule["checkin_retry_minutes"], maxCheckinRetryMinutes)
	}

	if err := f.intl.SaveSettings(context.Background(), map[string]any{
		"schedule": map[string]any{"checkin_retry_minutes": -1},
	}); err != nil {
		t.Fatalf("zero retry: %v", err)
	}
	view, _ = f.intl.SettingsView(context.Background())
	schedule, _ = view["schedule"].(map[string]any)
	if schedule["checkin_retry_minutes"] != 0 {
		t.Fatalf("negative retry = %#v, want 0", schedule["checkin_retry_minutes"])
	}

	if err := f.intl.SaveSettings(context.Background(), map[string]any{
		"schedule": map[string]any{"checkin_retry_minutes": "bad"},
	}); err == nil {
		t.Fatal("invalid retry interval was accepted")
	}
}

func TestJobsCheckinHourlyCatchUp(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-first", true, true, false)
	job := jobsByName(t, f.intl)["workbuddy-checkin"]
	f.intl.tasksNow = func() time.Time { return f.now }
	f.cn.tasksNow = func() time.Time { return f.now }
	at := func(hour, minute int) time.Time {
		return time.Date(2026, 11, 9, hour, minute, 0, 0, time.Local)
	}
	f.setNow(at(9, 0))
	if _, err := job.run(context.Background(), false); err != nil {
		t.Fatalf("initial checkin: %v", err)
	}
	first := f.cn.Pool().Get("cn-first")
	first.mu.Lock()
	first.Auth.LastCheckin = at(9, 0).Format(tasksDayLayout)
	first.mu.Unlock()

	late := f.addTaskAccount(t, "cn-late", true, true, false)
	late.mu.Lock()
	late.State.Disabled = true
	late.mu.Unlock()
	f.setNow(at(9, 30))
	if job.Due(at(9, 30)) {
		t.Fatal("same-hour catch-up must not run twice")
	}
	f.setNow(at(10, 0))
	if !job.Due(at(10, 0)) {
		t.Fatal("next clock hour should catch up the unchecked account")
	}
	if _, err := job.run(context.Background(), false); err != nil {
		t.Fatalf("catch-up checkin: %v", err)
	}
	late.mu.Lock()
	checked := strings.TrimSpace(late.Auth.LastCheckin)
	late.mu.Unlock()
	if checked == "" {
		t.Fatal("late auto-disabled account was not checked in")
	}
	if job.Due(at(10, 5)) {
		t.Fatal("checked accounts must not be retried in the same hour")
	}
	f.setNow(at(11, 0))
	if job.Due(at(11, 0)) {
		t.Fatal("checked accounts were still pending on the next hourly sweep")
	}
}

func TestCheckinForceRefreshAuthDisabled(t *testing.T) {
	f := newJobsFixture(t)
	account := f.addTaskAccount(t, "cn-auth-disabled", true, true, false)
	f.cn.tokenBaseURL = f.cn.tasksWebBaseURL
	token := makeJWT(t, map[string]any{
		"sub": "cn-auth-disabled", "iss": "https://www.workbuddy.cn/auth/realms/copilot",
		"exp": 4102444800, "jti": "rotated-auth-disabled",
	})
	refreshCalls := 0
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case tokenRefreshPath:
			refreshCalls++
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"accessToken": token, "refreshToken": "rotated", "expiresAt": 4102444800000,
			}}
		case tasksCheckinStatusPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"today_checked_in": false,
			}}
		case tasksCheckinPath:
			return http.StatusOK, map[string]any{"code": 0, "msg": "签到成功", "data": map[string]any{}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	}
	account.mu.Lock()
	account.State.Disabled = true
	account.State.DisabledBy = "auth"
	account.tokenExpired = true
	account.Auth.ExpiresAt = time.Now().Add(time.Hour)
	account.mu.Unlock()

	result, err := f.cn.runCheckin(context.Background(), account, taskTriggerScheduler)
	if err != nil || !result.OK {
		t.Fatalf("runCheckin = %+v, err=%v", result, err)
	}
	if refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", refreshCalls)
	}
	account.mu.RLock()
	disabled := account.State.Disabled
	account.mu.RUnlock()
	if disabled {
		t.Fatal("successful refresh did not clear auth auto-disable")
	}
}
