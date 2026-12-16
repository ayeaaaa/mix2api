package workbuddy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/checkinpacing"
)

func newCheckinRetryProvider(t *testing.T, handler func(*taskTestUpstream, *http.Request, []byte) (int, any), uids ...string) (*Provider, *taskTestUpstream) {
	t.Helper()
	dir := t.TempDir()
	for _, uid := range uids {
		writeTaskAccount(t, dir, uid, realmCN, nil)
	}
	fake, server := newTaskTestUpstream(t, func(fake *taskTestUpstream, r *http.Request, body []byte) (int, any) {
		switch r.URL.Path {
		case creditsCheckinPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"today_checked_in": false,
			}}
		case creditsSummaryPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{
				"IsPaidUser": false, "Packages": []any{},
			}}
		default:
			return handler(fake, r, body)
		}
	})
	provider, _ := setupTaskProvider(t, realmCN, dir, server.URL)
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.Local)
	provider.tasksNow = func() time.Time { return now }
	return provider, fake
}

func TestWorkBuddyCheckinAllRetriesTransientOnceWithBackoff(t *testing.T) {
	markers := []string{
		"请求处理中，请勿重复操作",
		"稍后重试",
		"Temporary failure in name resolution",
		"timeout",
		"超时",
	}
	for _, marker := range markers {
		t.Run(marker, func(t *testing.T) {
			var posts int
			provider, fake := newCheckinRetryProvider(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
				if r.URL.Path == tasksCheckinPath {
					posts++
					if posts == 1 {
						return http.StatusOK, map[string]any{"code": 10001, "msg": marker}
					}
					return http.StatusOK, map[string]any{"code": 0, "msg": "签到成功", "data": map[string]any{}}
				}
				return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
			}, "cn-retry")
			var sleeps []time.Duration
			provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
			provider.tasksRandFloat = func() float64 { return 0.5 }

			results, err := provider.CheckinAll(context.Background())
			if err != nil {
				t.Fatalf("CheckinAll: %v", err)
			}
			if len(results) != 1 || !results[0].OK {
				t.Fatalf("CheckinAll results = %+v, want one success", results)
			}
			if posts != 2 {
				t.Fatalf("checkin posts = %d, want 2 (initial + one retry)", posts)
			}
			if len(sleeps) != 1 || sleeps[0] != 7500*time.Millisecond {
				t.Fatalf("retry sleeps = %v, want one 7.5s sampled backoff", sleeps)
			}
			if fake.count(http.MethodPost, tasksCheckinPath) != 2 {
				t.Fatalf("recorded checkin calls = %d, want 2", fake.count(http.MethodPost, tasksCheckinPath))
			}
		})
	}

	t.Run("HTTP 429", func(t *testing.T) {
		var posts int
		provider, _ := newCheckinRetryProvider(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
			if r.URL.Path == tasksCheckinPath {
				posts++
				if posts == 1 {
					return http.StatusTooManyRequests, nil
				}
				return http.StatusOK, map[string]any{"code": 0, "msg": "签到成功", "data": map[string]any{}}
			}
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}, "cn-429")
		var sleeps []time.Duration
		provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
		provider.tasksRandFloat = func() float64 { return 0.5 }

		results, err := provider.CheckinAll(context.Background())
		if err != nil {
			t.Fatalf("CheckinAll: %v", err)
		}
		if len(results) != 1 || !results[0].OK {
			t.Fatalf("CheckinAll results = %+v, want one success", results)
		}
		if posts != 2 || len(sleeps) != 1 || sleeps[0] != 7500*time.Millisecond {
			t.Fatalf("posts=%d sleeps=%v, want 2 posts and one 7.5s sleep", posts, sleeps)
		}
	})

	t.Run("HTTP 429 with JSON message", func(t *testing.T) {
		var posts int
		provider, _ := newCheckinRetryProvider(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
			if r.URL.Path == tasksCheckinPath {
				posts++
				if posts == 1 {
					return http.StatusTooManyRequests, map[string]any{"msg": "Too Many Requests"}
				}
				return http.StatusOK, map[string]any{"code": 0, "msg": "签到成功", "data": map[string]any{}}
			}
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}, "cn-429-json")
		var sleeps []time.Duration
		provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
		provider.tasksRandFloat = func() float64 { return 0.5 }

		results, err := provider.CheckinAll(context.Background())
		if err != nil {
			t.Fatalf("CheckinAll: %v", err)
		}
		if len(results) != 1 || !results[0].OK {
			t.Fatalf("CheckinAll results = %+v, want one success after retry", results)
		}
		if posts != 2 || len(sleeps) != 1 || sleeps[0] != 7500*time.Millisecond {
			t.Fatalf("posts=%d sleeps=%v, want 2 posts and one 7.5s sleep", posts, sleeps)
		}
	})
}

func TestWorkBuddyCheckinAllDoesNotRetryNonTransientOrTwice(t *testing.T) {
	t.Run("non-transient", func(t *testing.T) {
		var posts int
		provider, _ := newCheckinRetryProvider(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
			if r.URL.Path == tasksCheckinPath {
				posts++
				return http.StatusOK, map[string]any{"code": 1, "msg": "签到失败"}
			}
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}, "cn-nontransient")
		var sleeps []time.Duration
		provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }

		results, err := provider.CheckinAll(context.Background())
		if err != nil {
			t.Fatalf("CheckinAll: %v", err)
		}
		if len(results) != 1 || results[0].OK {
			t.Fatalf("CheckinAll results = %+v, want one failure", results)
		}
		if posts != 1 || len(sleeps) != 0 {
			t.Fatalf("posts=%d sleeps=%v, want no retry for non-transient failure", posts, sleeps)
		}
	})

	t.Run("still failing retry", func(t *testing.T) {
		var posts int
		provider, _ := newCheckinRetryProvider(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
			if r.URL.Path == tasksCheckinPath {
				posts++
				return http.StatusOK, map[string]any{"code": 10001, "msg": "请求处理中，请勿重复操作"}
			}
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}, "cn-still-failing")
		var sleeps []time.Duration
		provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
		provider.tasksRandFloat = func() float64 { return 0 }

		results, err := provider.CheckinAll(context.Background())
		if err != nil {
			t.Fatalf("CheckinAll: %v", err)
		}
		if len(results) != 1 || results[0].OK {
			t.Fatalf("CheckinAll results = %+v, want failure", results)
		}
		if posts != 2 || len(sleeps) != 1 || sleeps[0] != 5*time.Second {
			t.Fatalf("posts=%d sleeps=%v, want exactly 2 attempts and one 5s sleep", posts, sleeps)
		}
	})
}

func TestWorkBuddyCheckinAllRetriesRealTransportTimeoutAndTemporaryDNS(t *testing.T) {
	cases := []struct {
		name string
		fail func(context.Context) error
	}{
		{
			name: "transport timeout",
			fail: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
		},
		{
			name: "temporary DNS failure",
			fail: func(context.Context) error {
				return &net.DNSError{
					Err:         "Temporary failure in name resolution",
					IsTemporary: true,
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var checkinAttempts int
			provider, fake := newCheckinRetryProvider(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
				if r.URL.Path == tasksCheckinPath {
					return http.StatusOK, map[string]any{"code": 0, "msg": "签到成功", "data": map[string]any{}}
				}
				return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
			}, "cn-real-transport")
			provider.tasksTimeout = 20 * time.Millisecond
			provider.tasksDoer = chatDoerFunc(func(ctx context.Context, req *http.Request, _ string) (*http.Response, error) {
				if req.URL.Path == tasksCheckinPath {
					checkinAttempts++
					if checkinAttempts == 1 {
						return nil, tc.fail(ctx)
					}
				}
				return http.DefaultClient.Do(req)
			})
			var sleeps []time.Duration
			provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
			provider.tasksRandFloat = func() float64 { return 0.5 }

			results, err := provider.CheckinAll(context.Background())
			if err != nil {
				t.Fatalf("CheckinAll: %v", err)
			}
			if len(results) != 1 || !results[0].OK {
				t.Fatalf("CheckinAll results = %+v, want one success after retry", results)
			}
			if checkinAttempts != 2 {
				t.Fatalf("checkin attempts = %d, want 2 (initial transport failure + retry)", checkinAttempts)
			}
			if len(sleeps) != 1 || sleeps[0] != 7500*time.Millisecond {
				t.Fatalf("retry sleeps = %v, want one 7.5s backoff", sleeps)
			}
			if got := fake.count(http.MethodPost, tasksCheckinPath); got != 1 {
				t.Fatalf("upstream checkin posts = %d, want 1 (retry succeeded)", got)
			}
		})
	}
}

func TestWorkBuddyCheckinManualDoesNotRetryTransient(t *testing.T) {
	var posts int
	provider, _ := newCheckinRetryProvider(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		if r.URL.Path == tasksCheckinPath {
			posts++
			return http.StatusOK, map[string]any{"code": 10001, "msg": "请求处理中，请勿重复操作"}
		}
		return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
	}, "cn-manual")
	var sleeps []time.Duration
	provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }

	result, err := provider.Checkin(context.Background(), "cn-manual")
	if err != nil {
		t.Fatalf("Checkin: %v", err)
	}
	if result.OK || posts != 1 || len(sleeps) != 0 {
		t.Fatalf("manual result=%+v posts=%d sleeps=%v, want single attempt", result, posts, sleeps)
	}
}

func TestWorkBuddyCheckinRetryRespectsContextCancellation(t *testing.T) {
	provider, _ := newCheckinRetryProvider(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		if r.URL.Path == tasksCheckinPath {
			return http.StatusOK, map[string]any{"code": 10001, "msg": "请求处理中，请勿重复操作"}
		}
		return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
	}, "cn-cancel")
	started := make(chan struct{})
	provider.tasksSleepContext = func(ctx context.Context, _ time.Duration) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := provider.CheckinAll(ctx)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("checkin retry never reached backoff sleep")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("CheckinAll error = %v, want context.Canceled", err)
	}
}

func TestJobsCheckinScheduledPathRetriesTransientOnce(t *testing.T) {
	f := newJobsFixture(t)
	f.addTaskAccount(t, "cn-job-retry", true, true, false)
	var posts int
	f.fake.handler = func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		switch r.URL.Path {
		case tasksCheckinPath:
			posts++
			if posts == 1 {
				return http.StatusOK, map[string]any{"code": 10001, "msg": "请求处理中，请勿重复操作"}
			}
			return http.StatusOK, map[string]any{"code": 0, "msg": "签到成功", "data": map[string]any{}}
		case tasksCheckinStatusPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"today_checked_in": false}}
		case creditsSummaryPath:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{"IsPaidUser": false, "Packages": []any{}}}
		default:
			return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
		}
	}
	var sleeps []time.Duration
	f.cn.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	f.cn.tasksRandFloat = func() float64 { return 0.5 }
	job := jobsByName(t, f.intl)["workbuddy-checkin"]
	result, err := job.run(context.Background(), true)
	if err != nil {
		t.Fatalf("scheduled checkin job: %v", err)
	}
	if result.Succeeded != 1 || result.Failed != 0 {
		t.Fatalf("job result = %+v, want one success", result)
	}
	if posts != 2 {
		t.Fatalf("scheduled checkin posts = %d, want 2", posts)
	}
	if len(sleeps) != 1 || sleeps[0] != 7500*time.Millisecond {
		t.Fatalf("scheduled retry sleeps = %v, want one 7.5s backoff", sleeps)
	}
}

func TestWorkBuddyCheckinRetryUsesCheckinPacingRange(t *testing.T) {
	// Guard against accidentally using the 3-8s batch pacing range for the
	// transient retry: the retry backoff must stay within 5-10s.
	provider, _ := newCheckinRetryProvider(t, func(_ *taskTestUpstream, r *http.Request, _ []byte) (int, any) {
		if r.URL.Path == tasksCheckinPath {
			return http.StatusOK, map[string]any{"code": 10001, "msg": "稍后重试"}
		}
		return http.StatusOK, map[string]any{"code": 0, "data": map[string]any{}}
	}, "cn-range")
	if _, err := provider.store.Merge(map[string]any{
		checkinpacing.SettingKeyDelayMin: 0.0,
		checkinpacing.SettingKeyDelayMax: 0.0,
	}); err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	provider.tasksSleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	provider.tasksRandFloat = func() float64 { return 1 }

	if _, err := provider.CheckinAll(context.Background()); err != nil {
		t.Fatalf("CheckinAll: %v", err)
	}
	if len(sleeps) != 1 || sleeps[0] != 10*time.Second {
		t.Fatalf("retry sleeps = %v, want one 10s backoff", sleeps)
	}
	if strings.TrimSpace(provider.store.Path) == "" {
		t.Fatal("store path empty")
	}
}
