package workbuddy

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
)

func addRouteAuthAccount(t *testing.T, provider *Provider, auth Auth) *Account {
	t.Helper()
	auth.Realm = provider.realm
	if auth.Domain == "" {
		if provider.realm == realmCN {
			auth.Domain = "www.workbuddy.cn"
		} else {
			auth.Domain = "www.workbuddy.ai"
		}
	}
	if auth.AccessToken == "" {
		auth.AccessToken = wbRouteToken(t, auth.UID, provider.realm)
	}
	if auth.RefreshToken == "" {
		auth.RefreshToken = "refresh-" + auth.UID
	}
	auth.Platform = "CLI"
	auth.Source = sourceOAuth
	auth.Enabled = true
	auth.EnabledSet = true
	auth.TasksEnabled = true
	auth.TasksEnabledSet = true
	account, err := provider.Pool().Add(auth)
	if err != nil {
		t.Fatalf("add account %s: %v", auth.UID, err)
	}
	return account
}

func TestIntlCheckinSettingDefaultSaveInvalidAndCorruptFailClosed(t *testing.T) {
	f := newWBRoutesFixture(t)

	view, err := f.intl.SettingsView(context.Background())
	if err != nil {
		t.Fatalf("SettingsView: %v", err)
	}
	if view["intl_checkin"] != true {
		t.Fatalf("default intl_checkin = %#v, want true", view["intl_checkin"])
	}

	if err := f.intl.SaveSettings(context.Background(), map[string]any{"intl_checkin": false}); err != nil {
		t.Fatalf("SaveSettings intl_checkin=false: %v", err)
	}
	view, _ = f.intl.SettingsView(context.Background())
	if view["intl_checkin"] != false {
		t.Fatalf("saved intl_checkin = %#v, want false", view["intl_checkin"])
	}
	if err := f.intl.SaveSettings(context.Background(), map[string]any{"intl_checkin": true}); err != nil {
		t.Fatalf("SaveSettings intl_checkin=true: %v", err)
	}
	view, _ = f.intl.SettingsView(context.Background())
	if view["intl_checkin"] != true {
		t.Fatalf("round-tripped intl_checkin = %#v, want true", view["intl_checkin"])
	}

	err = f.intl.SaveSettings(context.Background(), map[string]any{"intl_checkin": "false"})
	if err == nil || !strings.Contains(err.Error(), "intl_checkin must be true or false") {
		t.Fatalf("non-bool intl_checkin err = %v", err)
	}

	// A corrupt settings file must fail closed for the automatic intl check-in
	// switch instead of silently acting on the default-on value.
	if err := os.WriteFile(f.store.Path, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f.intl.intlCheckinEnabled() {
		t.Fatal("corrupt settings kept intl_checkin enabled")
	}
	view, _ = f.intl.SettingsView(context.Background())
	if view["intl_checkin"] != false {
		t.Fatalf("settings view intl_checkin on corrupt settings = %#v, want false", view["intl_checkin"])
	}
}

func TestTasksIntlCheckinUsesIntlBillingAndSkipsCNStatus(t *testing.T) {
	t.Setenv("WB_BILLING_UPSTREAM", "")
	defaultIntl, _ := newPoolProvider(t, realmIntl, t.TempDir())
	if got := defaultIntl.taskBillingBase(); got != "https://www.workbuddy.ai" {
		t.Fatalf("intl taskBillingBase = %q, want https://www.workbuddy.ai", got)
	}
	defaultCN, _ := newPoolProvider(t, realmCN, t.TempDir())
	if got := defaultCN.taskBillingBase(); got != "https://www.codebuddy.cn" {
		t.Fatalf("cn taskBillingBase = %q, want https://www.codebuddy.cn", got)
	}

	dir := t.TempDir()
	writeTaskAccount(t, dir, "intl-checkin", realmIntl, map[string]any{
		"accessToken": "secret-intl-access",
		"nickname":    "Intl Tester",
	})
	var checkinCalls, statusCalls int
	fake, server := newTaskTestUpstream(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case "/v2/billing/meter/checkin-activity-status":
			statusCalls++
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"today_checked_in": true}}
		case "/v2/billing/meter/daily-checkin":
			checkinCalls++
			return http.StatusOK, map[string]any{
				"code": 0,
				"msg":  "OK",
				"data": map[string]any{"credit": 25, "streak_days": 1},
			}
		case creditsGetUserResourcePath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"Response": map[string]any{"Data": map[string]any{"Accounts": []any{}}}}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	})
	provider, pool := setupTaskProvider(t, realmIntl, dir, server.URL)
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	provider.tasksNow = func() time.Time { return now }

	result, err := provider.Checkin(context.Background(), "intl-checkin")
	if err != nil {
		t.Fatalf("intl Checkin: %v", err)
	}
	if !result.OK || result.State != "checked" || result.Skipped {
		t.Fatalf("intl checkin result = %+v", result)
	}
	if checkinCalls != 1 {
		t.Fatalf("intl checkin POSTs = %d, want 1", checkinCalls)
	}
	if statusCalls != 0 || fake.count(http.MethodPost, tasksCheckinStatusPath) != 0 {
		t.Fatalf("intl checkin called CN status endpoint %d times", statusCalls)
	}
	if fake.count(http.MethodPost, tasksCheckinPath) != 1 {
		t.Fatalf("intl daily-checkin path count = %d, want 1", fake.count(http.MethodPost, tasksCheckinPath))
	}
	account := accountByUID(t, pool, "intl-checkin")
	account.mu.RLock()
	lastCheckin := account.Auth.LastCheckin
	credits := cloneCreditSnapshot(account.Credits)
	account.mu.RUnlock()
	if !strings.HasPrefix(lastCheckin, "2026-12-17") {
		t.Fatalf("intl lastCheckin = %q", lastCheckin)
	}
	if credits == nil || credits.Checkin == nil || !credits.Checkin.TodayCheckedIn {
		t.Fatalf("intl checkin credits not persisted: %+v", credits)
	}
	if result.Activity == nil || result.Activity.Task != taskCheckinTask || result.Activity.Realm != realmIntl || !result.Activity.OK {
		t.Fatalf("intl checkin activity = %+v", result.Activity)
	}
}

func TestTasksCheckinViewAndIntlCheckinAll(t *testing.T) {
	dir := t.TempDir()
	writeTaskAccount(t, dir, "intl-personal", realmIntl, nil)
	writeTaskAccount(t, dir, "cn-key", realmCN, map[string]any{
		"accessToken": "ck_key.secret", "apiKey": true,
	})
	writeTaskAccount(t, dir, "intl-ent", realmIntl, map[string]any{"enterpriseId": "ent-1"})
	writeTaskAccount(t, dir, "cn-personal", realmCN, nil)
	var checkinUIDs []string
	_, server := newTaskTestUpstream(t, func(_ *taskTestUpstream, r *http.Request, raw []byte) (int, any) {
		switch r.URL.Path {
		case "/v2/billing/meter/daily-checkin":
			checkinUIDs = append(checkinUIDs, "hit")
			return http.StatusOK, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	})

	intl, intlPool := setupTaskProvider(t, realmIntl, dir, server.URL)
	if view := intlPool.Get("intl-personal").View(); !view.CanCheckin {
		t.Fatal("intl personal view CanCheckin = false, want true")
	}
	if view := intlPool.Get("intl-ent").View(); view.CanCheckin {
		t.Fatal("intl enterprise view CanCheckin = true, want false")
	}
	cn, cnPool := setupTaskProvider(t, realmCN, dir, server.URL)
	if view := cnPool.Get("cn-personal").View(); !view.CanCheckin {
		t.Fatal("cn personal view CanCheckin = false, want true")
	}
	if view := cnPool.Get("cn-key").View(); view.CanCheckin {
		t.Fatal("API key view CanCheckin = true, want false")
	}
	if rows, err := intl.CheckinAll(context.Background()); err != nil || len(rows) != 1 || !rows[0].OK || rows[0].UID != "intl-personal" {
		t.Fatalf("intl CheckinAll = %+v, %v; want only intl-personal", rows, err)
	}
	if len(checkinUIDs) != 1 {
		t.Fatalf("intl CheckinAll checkin calls = %d, want 1", len(checkinUIDs))
	}
	if rows, err := cn.CheckinAll(context.Background()); err != nil || len(rows) != 1 || rows[0].UID != "cn-personal" {
		t.Fatalf("cn CheckinAll = %+v, %v; want only cn-personal", rows, err)
	}
}

func TestRoutesAccountsCheckinRealmSelectionAndMismatch(t *testing.T) {
	f := newWBRoutesFixture(t)
	wbRouteAddAccount(t, f.intl, "intl-a", realmIntl, nil)
	wbRouteAddAccount(t, f.cn, "cn-a", realmCN, nil)
	addRouteAuthAccount(t, f.intl, Auth{UID: "intl-ent", EnterpriseID: "ent-1"})

	var checkinUIDs []string
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, raw []byte) (int, any) {
		switch r.URL.Path {
		case tasksCheckinStatusPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"today_checked_in": false}}
		case "/v2/billing/meter/daily-checkin":
			body := map[string]any{}
			_ = json.Unmarshal(raw, &body)
			// The auth header carries the account's bearer token; record which
			// fixture account it belonged to by matching the uid claim suffix.
			checkinUIDs = append(checkinUIDs, r.Header.Get("Authorization"))
			return http.StatusOK, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	}

	rec := f.do(http.MethodPost, "/accounts/checkin", map[string]any{"realm": "intl"})
	if rec.Code != http.StatusOK {
		t.Fatalf("intl batch status=%d body=%s", rec.Code, rec.Body)
	}
	results := wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["results"])
	if len(results) != 1 || wbRouteText(results[0]["uid"]) != "intl-a" || results[0]["ok"] != true {
		t.Fatalf("intl batch results = %#v, want only intl-a", results)
	}
	if len(checkinUIDs) != 1 {
		t.Fatalf("intl batch upstream calls = %d, want 1", len(checkinUIDs))
	}

	// Default realm remains cn when omitted or empty.
	rec = f.do(http.MethodPost, "/accounts/checkin", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("default realm status=%d body=%s", rec.Code, rec.Body)
	}
	results = wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["results"])
	if len(results) != 1 || wbRouteText(results[0]["uid"]) != "cn-a" {
		t.Fatalf("default realm results = %#v, want only cn-a", results)
	}
	rec = f.do(http.MethodPost, "/accounts/checkin", map[string]any{"realm": ""})
	if rec.Code != http.StatusOK {
		t.Fatalf("empty realm status=%d body=%s", rec.Code, rec.Body)
	}

	beforeCalls := len(checkinUIDs)
	for _, payload := range []map[string]any{
		{"realm": "bad"},
		{"uid": "intl-a", "realm": "cn"},
		{"uid": "cn-a", "realm": "intl"},
	} {
		rec = f.do(http.MethodPost, "/accounts/checkin", payload)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("payload %#v status=%d body=%s, want 400", payload, rec.Code, rec.Body)
		}
		if payload["realm"] == "bad" && !strings.Contains(rec.Body.String(), "realm must be cn or intl") {
			t.Fatalf("invalid realm message = %s", rec.Body)
		}
		if payload["uid"] != nil && !strings.Contains(rec.Body.String(), "account realm mismatch") {
			t.Fatalf("mismatch message = %s", rec.Body)
		}
	}
	if len(checkinUIDs) != beforeCalls {
		t.Fatalf("invalid/mismatched requests reached upstream: %d -> %d", beforeCalls, len(checkinUIDs))
	}

	// A single uid without an explicit realm resolves across both realms.
	intl := f.intl.Pool().Get("intl-a")
	intl.mu.Lock()
	intl.Auth.LastCheckin = ""
	intl.mu.Unlock()
	rec = f.do(http.MethodPost, "/accounts/checkin", map[string]any{"uid": "intl-a"})
	if rec.Code != http.StatusOK {
		t.Fatalf("single uid status=%d body=%s", rec.Code, rec.Body)
	}
	results = wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["results"])
	if len(results) != 1 || wbRouteText(results[0]["uid"]) != "intl-a" || results[0]["ok"] != true {
		t.Fatalf("single uid results = %#v", results)
	}
}

func TestRoutesAccountsCheckinBatchAlreadyForceAndPacing(t *testing.T) {
	f := newWBRoutesFixture(t)
	wbRouteAddAccount(t, f.intl, "a", realmIntl, nil)
	wbRouteAddAccount(t, f.intl, "b", realmIntl, nil)
	wbRouteAddAccount(t, f.intl, "c", realmIntl, nil)
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local)
	f.intl.tasksNow = func() time.Time { return now }
	f.cn.tasksNow = func() time.Time { return now }

	if _, err := f.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	f.intl.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	f.intl.tasksRandFloat = func() float64 { return 0.5 }
	f.intl.tasksRandInt = func(n int) int { return n - 1 } // keep a,b,c order
	f.cn.tasksSleep = f.intl.tasksSleep

	a := f.intl.Pool().Get("a")
	a.mu.Lock()
	a.Auth.LastCheckin = now.Format(tasksTimeLayout)
	a.mu.Unlock()

	rec := f.do(http.MethodPost, "/accounts/checkin", map[string]any{"realm": "intl"})
	if rec.Code != http.StatusOK {
		t.Fatalf("batch status=%d body=%s", rec.Code, rec.Body)
	}
	results := wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["results"])
	if len(results) != 3 {
		t.Fatalf("batch results = %#v, want 3", results)
	}
	var skipped, checked []map[string]any
	for _, row := range results {
		if row["state"] == "already" {
			skipped = append(skipped, row)
		} else if row["ok"] == true {
			checked = append(checked, row)
		}
	}
	if len(skipped) != 1 || wbRouteText(skipped[0]["uid"]) != "a" || skipped[0]["msg"] != "今天已签到（已跳过）" {
		t.Fatalf("already-skipped rows = %#v", skipped)
	}
	if _, hasData := skipped[0]["data"]; hasData {
		t.Fatalf("already-skipped row carried data: %#v", skipped[0])
	}
	if len(checked) != 2 {
		t.Fatalf("checked rows = %#v, want b and c", checked)
	}
	if got := f.fake.count(http.MethodPost, tasksCheckinPath); got != 2 {
		t.Fatalf("batch checkin posts = %d, want 2 (a skipped)", got)
	}
	if len(sleeps) != 1 || sleeps[0] != 1500*time.Millisecond {
		t.Fatalf("batch pacing sleeps = %v, want one 1.5s delay between two real calls", sleeps)
	}

	// force:true bypasses the already-checked-in skip and re-hits upstream for
	// all three accounts, with pacing only between consecutive calls.
	sleeps = nil
	rec = f.do(http.MethodPost, "/accounts/checkin", map[string]any{"realm": "intl", "force": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("force batch status=%d body=%s", rec.Code, rec.Body)
	}
	results = wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["results"])
	if len(results) != 3 {
		t.Fatalf("force results = %#v, want 3", results)
	}
	for _, row := range results {
		if row["ok"] != true || row["state"] == "already" {
			t.Fatalf("force row = %#v, want fresh success", row)
		}
	}
	if got := f.fake.count(http.MethodPost, tasksCheckinPath); got != 5 {
		t.Fatalf("force checkin posts total = %d, want 5", got)
	}
	if len(sleeps) != 2 {
		t.Fatalf("force pacing sleeps = %v, want 2 delays between 3 calls", sleeps)
	}

	// Single uid stays immediate: no shuffle and no pacing delay.
	cleared := f.intl.Pool().Get("a")
	cleared.mu.Lock()
	cleared.Auth.LastCheckin = ""
	cleared.mu.Unlock()
	sleeps = nil
	rec = f.do(http.MethodPost, "/accounts/checkin", map[string]any{"uid": "a", "realm": "intl"})
	if rec.Code != http.StatusOK {
		t.Fatalf("single uid status=%d body=%s", rec.Code, rec.Body)
	}
	if len(sleeps) != 0 {
		t.Fatalf("single uid slept: %v", sleeps)
	}
}

func TestJobsIntlCheckinFixedScheduleSwitchAndStatus(t *testing.T) {
	f := newJobsFixture(t)
	f.addIntlTaskAccount(t, "intl-job", true, true)
	if _, err := f.store.Merge(map[string]any{
		"schedule": map[string]any{
			"checkin":      []any{10, 20},
			"checkin_time": "08:45",
		},
	}); err != nil {
		t.Fatal(err)
	}
	jobs := jobsByName(t, f.intl)
	job := jobs["workbuddy-intl-checkin"]
	if job == nil {
		t.Fatal("workbuddy-intl-checkin job is missing")
	}
	if _, ok := jobs["workbuddy-checkin"]; !ok {
		t.Fatal("workbuddy-checkin job is missing")
	}

	f.setNow(time.Date(2026, 12, 17, 8, 45, 0, 0, time.Local))
	if job.Due(f.now) {
		t.Fatal("intl checkin followed CN checkin_time override")
	}
	f.setNow(time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local))
	if job.Due(f.now) {
		t.Fatal("intl checkin due before configured 10:00 slot")
	}
	f.setNow(time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local))
	if !job.Due(f.now) {
		t.Fatal("intl checkin not due at configured 10:00 slot")
	}
	if err := job.Run(context.Background()); err != nil {
		t.Fatalf("intl checkin run: %v", err)
	}
	if got := f.fake.count(http.MethodPost, tasksCheckinPath); got != 1 {
		t.Fatalf("intl checkin job posts = %d, want 1", got)
	}
	if got := f.fake.count(http.MethodPost, tasksCheckinStatusPath); got != 0 {
		t.Fatalf("intl checkin job called CN status %d times, want 0", got)
	}
	if job.Due(f.now) {
		t.Fatal("intl checkin still due immediately after run")
	}
	if status := f.intl.SchedulerStatus(); !strings.Contains(wbRouteText(status["mode_intl"]), "10:00/20:00") {
		t.Fatalf("mode_intl = %q, want intl checkin schedule", status["mode_intl"])
	}

	// Disabling the switch suppresses automatic runs but RunForce still works.
	disabled := newJobsFixture(t)
	disabled.addIntlTaskAccount(t, "intl-off", true, true)
	if _, err := disabled.store.Merge(map[string]any{"intl_checkin": false}); err != nil {
		t.Fatal(err)
	}
	offJob := jobsByName(t, disabled.intl)["workbuddy-intl-checkin"]
	disabled.setNow(time.Date(2026, 12, 17, 9, 0, 0, 0, time.Local))
	if offJob.Due(disabled.now) {
		t.Fatal("intl checkin due while disabled")
	}
	report, err := offJob.run(context.Background(), false)
	if err != nil {
		t.Fatalf("disabled intl checkin run: %v", err)
	}
	if report.Ran || disabled.fake.count(http.MethodPost, tasksCheckinPath) != 0 {
		t.Fatalf("disabled intl checkin ran: %+v posts=%d", report, disabled.fake.count(http.MethodPost, tasksCheckinPath))
	}
	if status := disabled.intl.SchedulerStatus(); !strings.Contains(wbRouteText(status["mode_intl"]), "未启用") {
		t.Fatalf("disabled mode_intl = %q, want 未启用", status["mode_intl"])
	}
	report, err = offJob.RunForce(context.Background())
	if err != nil || report.Succeeded != 1 {
		t.Fatalf("forced disabled intl checkin = %+v, err=%v", report, err)
	}
	if got := disabled.fake.count(http.MethodPost, tasksCheckinPath); got != 1 {
		t.Fatalf("forced disabled intl checkin posts = %d, want 1", got)
	}
}

func TestJobsIntlCheckinIgnoresLegacyTaskGapDelay(t *testing.T) {
	f := newJobsFixture(t)
	f.addIntlTaskAccount(t, "a", true, true)
	f.addIntlTaskAccount(t, "b", true, true)
	f.addIntlTaskAccount(t, "off", false, true)
	if _, err := f.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 1.0,
		checkinpacing.SettingKeyDelayMax: 2.0,
	}); err != nil {
		t.Fatal(err)
	}
	f.intl.tasksGap = 7 * time.Second
	var sleeps []time.Duration
	f.intl.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	f.intl.tasksRandFloat = func() float64 { return 0.5 }
	f.intl.tasksRandInt = func(n int) int { return n - 1 }

	job := jobsByName(t, f.intl)["workbuddy-intl-checkin"]
	report, err := job.RunForce(context.Background())
	if err != nil {
		t.Fatalf("RunForce: %v", err)
	}
	if report.Succeeded != 2 || report.Skipped != 1 {
		t.Fatalf("report = %+v, want 2 succeeded and 1 skipped", report)
	}
	if len(sleeps) != 1 || sleeps[0] != 1500*time.Millisecond {
		t.Fatalf("sleeps = %v, want only the checkin pacing delay between two active calls", sleeps)
	}
	if got := f.fake.count(http.MethodPost, tasksCheckinPath); got != 2 {
		t.Fatalf("intl checkin posts = %d, want 2", got)
	}
}

func TestCheckinExcludesBannedAccounts(t *testing.T) {
	dir := t.TempDir()
	writeTaskAccount(t, dir, "intl-banned", realmIntl, nil)
	writeTaskAccount(t, dir, "intl-ok", realmIntl, nil)
	writeTaskAccount(t, dir, "cn-banned", realmCN, nil)
	var calls int
	_, server := newTaskTestUpstream(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case "/v2/billing/meter/daily-checkin":
			calls++
			return http.StatusOK, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	})
	intl, intlPool := setupTaskProvider(t, realmIntl, dir, server.URL)
	banned := accountByUID(t, intlPool, "intl-banned")
	banned.mu.Lock()
	if banned.Auth.Extra == nil {
		banned.Auth.Extra = map[string]json.RawMessage{}
	}
	banned.Auth.Extra["accountBanned"] = json.RawMessage("true")
	banned.Auth.SetEnabled(true)
	banned.Auth.SetTasksEnabled(true)
	banned.State.Disabled = false
	banned.mu.Unlock()

	if view := banned.View(); view.CanCheckin {
		t.Fatal("banned account view CanCheckin = true, want false")
	}
	if view := intlPool.Get("intl-ok").View(); !view.CanCheckin {
		t.Fatal("eligible account view CanCheckin = false, want true")
	}
	if rows, err := intl.CheckinAll(context.Background()); err != nil || len(rows) != 1 || rows[0].UID != "intl-ok" {
		t.Fatalf("intl CheckinAll = %+v, %v; want only intl-ok", rows, err)
	}
	manual, err := intl.Checkin(context.Background(), "intl-banned")
	if err != nil {
		t.Fatalf("banned manual Checkin: %v", err)
	}
	if manual.OK || manual.Error == "" {
		t.Fatalf("banned manual Checkin = %+v, want rejection", manual)
	}
	if calls != 1 {
		t.Fatalf("checkin upstream calls = %d, want 1 (banned account never called)", calls)
	}

	cn, cnPool := setupTaskProvider(t, realmCN, dir, server.URL)
	cnBanned := accountByUID(t, cnPool, "cn-banned")
	cnBanned.mu.Lock()
	if cnBanned.Auth.Extra == nil {
		cnBanned.Auth.Extra = map[string]json.RawMessage{}
	}
	cnBanned.Auth.Extra["accountBanned"] = json.RawMessage("true")
	cnBanned.Auth.SetEnabled(true)
	cnBanned.Auth.SetTasksEnabled(true)
	cnBanned.State.Disabled = false
	cnBanned.mu.Unlock()
	if view := cnBanned.View(); view.CanCheckin {
		t.Fatal("cn banned account view CanCheckin = true, want false")
	}
	if rows, err := cn.CheckinAll(context.Background()); err != nil || len(rows) != 0 {
		t.Fatalf("cn CheckinAll banned = %+v, %v; want none", rows, err)
	}
	if calls != 1 {
		t.Fatalf("checkin upstream calls after cn batch = %d, want 1", calls)
	}
}
