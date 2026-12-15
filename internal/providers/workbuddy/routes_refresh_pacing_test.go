package workbuddy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
)

func refreshPacingFixture(t *testing.T, uids ...string) (*wbRoutesFixture, map[string]string) {
	t.Helper()
	f := newWBRoutesFixture(t)
	tokens := make(map[string]string, len(uids))
	for _, uid := range uids {
		tokens[uid] = wbRouteToken(t, uid, realmIntl)
		wbRouteAddAccount(t, f.intl, uid, realmIntl, nil)
	}
	f.intl.tokenBaseURL = f.server.URL
	return f, tokens
}

func setRefreshPacingSettings(t *testing.T, f *wbRoutesFixture, min, max float64) {
	t.Helper()
	if _, err := f.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: min,
		checkinpacing.SettingKeyDelayMax: max,
	}); err != nil {
		t.Fatalf("merge pacing settings: %v", err)
	}
}

func installRefreshRecorder(t *testing.T, f *wbRoutesFixture, tokens map[string]string) (func() []string, *[]time.Duration, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var order []string
	var sleeps []time.Duration
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		if r.URL.Path == tokenRefreshPath {
			uid := r.Header.Get("X-User-Id")
			mu.Lock()
			order = append(order, uid)
			mu.Unlock()
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"accessToken":  tokens[uid],
				"refreshToken": "rotated-" + uid,
				"expiresAt":    4102444800000,
			}}
		}
		return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
	}
	f.intl.tasksSleep = func(d time.Duration) {
		mu.Lock()
		sleeps = append(sleeps, d)
		mu.Unlock()
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), order...)
	}, &sleeps, &mu
}

func TestRoutesRefreshBatchShufflesDelaysAndReturnsOriginalOrder(t *testing.T) {
	f, tokens := refreshPacingFixture(t, "uid-a", "uid-b", "uid-c", "uid-skip")
	skip := f.intl.Pool().Get("uid-skip")
	skip.mu.Lock()
	skip.Auth.RefreshToken = ""
	skip.mu.Unlock()
	setRefreshPacingSettings(t, f, 1, 2)
	order, sleeps, mu := installRefreshRecorder(t, f, tokens)
	f.intl.tasksRandFloat = func() float64 { return 0.5 }
	f.intl.tasksRandInt = func(int) int { return 0 }

	rec := f.do(http.MethodPost, "/accounts/refresh", map[string]any{"realm": "intl"})
	if rec.Code != http.StatusOK {
		t.Fatalf("batch refresh status=%d body=%s", rec.Code, rec.Body)
	}
	rows := wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["results"])
	wantUIDs := []string{"uid-a", "uid-b", "uid-c", "uid-skip"}
	if len(rows) != len(wantUIDs) {
		t.Fatalf("refresh rows = %#v, want %d rows", rows, len(wantUIDs))
	}
	for index, want := range wantUIDs {
		if got := wbRouteText(rows[index]["uid"]); got != want {
			t.Fatalf("result[%d].uid = %q, want original order %q (rows=%#v)", index, got, want, rows)
		}
	}
	if rows[0]["ok"] != true || rows[1]["ok"] != true || rows[2]["ok"] != true {
		t.Fatalf("real refresh rows = %#v, want ok", rows)
	}
	if rows[3]["ok"] != false || wbRouteText(rows[3]["error"]) == "" {
		t.Fatalf("skipped row = %#v, want no-refresh-token error", rows[3])
	}

	gotOrder := order()
	wantOrder := []string{"uid-b", "uid-c", "uid-a"}
	if strings.Join(gotOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("refresh call order = %v, want shuffled %v", gotOrder, wantOrder)
	}
	mu.Lock()
	gotSleeps := append([]time.Duration(nil), (*sleeps)...)
	mu.Unlock()
	if len(gotSleeps) != 2 {
		t.Fatalf("pacing sleeps = %v, want 2 delays between 3 real refreshes", gotSleeps)
	}
	for _, delay := range gotSleeps {
		if delay != 1500*time.Millisecond {
			t.Fatalf("pacing delay = %v, want 1.5s", delay)
		}
	}
}

func TestRoutesRefreshBatchUsesDefaultPacingRange(t *testing.T) {
	f, tokens := refreshPacingFixture(t, "uid-a", "uid-b")
	order, sleeps, mu := installRefreshRecorder(t, f, tokens)
	f.intl.tasksRandFloat = func() float64 { return 0.5 }
	f.intl.tasksRandInt = func(int) int { return 0 }

	rec := f.do(http.MethodPost, "/accounts/refresh", map[string]any{"realm": "intl"})
	if rec.Code != http.StatusOK {
		t.Fatalf("batch refresh status=%d body=%s", rec.Code, rec.Body)
	}
	if len(order()) != 2 {
		t.Fatalf("refresh calls = %v, want 2", order())
	}
	mu.Lock()
	gotSleeps := append([]time.Duration(nil), (*sleeps)...)
	mu.Unlock()
	if len(gotSleeps) != 1 || gotSleeps[0] != 5500*time.Millisecond {
		t.Fatalf("default pacing sleeps = %v, want one 5.5s delay (3-8s midpoint)", gotSleeps)
	}
}

func TestRoutesRefreshSingleUIDIsImmediate(t *testing.T) {
	f, tokens := refreshPacingFixture(t, "uid-a", "uid-b")
	setRefreshPacingSettings(t, f, 10, 20)
	order, sleeps, mu := installRefreshRecorder(t, f, tokens)

	rec := f.do(http.MethodPost, "/accounts/refresh", map[string]any{"uid": "uid-b", "realm": "intl"})
	if rec.Code != http.StatusOK {
		t.Fatalf("single refresh status=%d body=%s", rec.Code, rec.Body)
	}
	rows := wbRouteObjects(t, decodeWBRoutesJSON(t, rec)["results"])
	if len(rows) != 1 || wbRouteText(rows[0]["uid"]) != "uid-b" || rows[0]["ok"] != true {
		t.Fatalf("single refresh rows = %#v", rows)
	}
	if got := order(); len(got) != 1 || got[0] != "uid-b" {
		t.Fatalf("single refresh calls = %v, want only uid-b", got)
	}
	mu.Lock()
	gotSleeps := append([]time.Duration(nil), (*sleeps)...)
	mu.Unlock()
	if len(gotSleeps) != 0 {
		t.Fatalf("single uid refresh slept: %v", gotSleeps)
	}
}

func TestRoutesRefreshBatchContextCancellationStopsLoop(t *testing.T) {
	f, tokens := refreshPacingFixture(t, "uid-a", "uid-b", "uid-c")
	setRefreshPacingSettings(t, f, 1, 2)
	order, _, _ := installRefreshRecorder(t, f, tokens)
	f.intl.tasksRandInt = func(int) int { return 0 }
	f.intl.tasksRandFloat = func() float64 { return 0.5 }
	started := make(chan struct{})
	f.intl.tasksSleepContext = func(ctx context.Context, _ time.Duration) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}

	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodPost, "/accounts/refresh", strings.NewReader(`{"realm":"intl"}`))
	request = request.WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		f.mux.ServeHTTP(recorder, request)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("batch refresh never reached inter-account pause")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("batch refresh did not stop after context cancellation")
	}
	if got := order(); len(got) != 1 {
		t.Fatalf("refresh calls after cancellation = %v, want 1", got)
	}
	body := map[string]any{}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode canceled response %q: %v", recorder.Body.String(), err)
	}
	rows := wbRouteObjects(t, body["results"])
	if len(rows) != 1 {
		t.Fatalf("canceled refresh results = %#v, want only completed row", rows)
	}
}
