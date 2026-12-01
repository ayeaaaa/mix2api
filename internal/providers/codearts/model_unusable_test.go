package codearts

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestModelUnusableMarkAndExpiry(t *testing.T) {
	account := &Account{}
	now := time.Now()
	if reason, ok := account.ModelUnusable("glm-5.2", now); ok || reason != "" {
		t.Fatalf("fresh account unusable = %q/%v", reason, ok)
	}
	account.MarkModelUnusable("GLM-5.2", "当前账号无权调用该模型", modelUnusableTTL, now)
	if reason, ok := account.ModelUnusable("glm-5.2", now); !ok || reason != "当前账号无权调用该模型" {
		t.Fatalf("marked unusable = %q/%v", reason, ok)
	}
	if reason, ok := account.ModelUnusable("GLM-5.3-Flash", now); ok {
		t.Fatalf("sibling model marked: %q", reason)
	}
	account.MarkModelUsable("glm-5.2")
	if reason, ok := account.ModelUnusable("glm-5.2", now); ok || reason != "" {
		t.Fatalf("cleared unusable = %q/%v", reason, ok)
	}

	// Expired conclusions stop blocking and are pruned.
	account.MarkModelUnusable("glm-5.2", "模型未在当前账号注册", time.Minute, now)
	later := now.Add(2 * time.Minute)
	if reason, ok := account.ModelUnusable("glm-5.2", later); ok || reason != "" {
		t.Fatalf("expired unusable = %q/%v", reason, ok)
	}
}

func TestModelUnusableSnapshotForView(t *testing.T) {
	account := &Account{Auth: testAuth("snap")}
	now := time.Now()
	account.MarkModelUnusable("glm-5.2", "当前账号无权调用该模型", modelUnusableTTL, now)
	_ = now
	snapshot := account.modelUnusableSnapshot(now)
	if len(snapshot) != 1 {
		t.Fatalf("snapshot = %#v, want 1 entry", snapshot)
	}
	entry := snapshot[0]
	if entry["model"] != "glm-5.2" || entry["reason"] != "当前账号无权调用该模型" {
		t.Fatalf("snapshot entry = %#v", entry)
	}
	if until, ok := entry["until"].(string); !ok || until == "" {
		t.Fatalf("snapshot until = %#v, want a formatted time", entry["until"])
	}
}

// A model-permission failure must not disable or cool the account: only the
// (account, model) pair is excluded, whether the upstream wraps the error in
// 403 or 502.
func TestModelUnusableNoAccountWidePenalty(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var fake *t5Fake
			fake, _ = newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
				if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
					t5WriteSuccess(w)
					return
				}
				captures := fake.snapshot()
				model := modelText(captures[len(captures)-1].Body["model"])
				if strings.EqualFold(model, "GLM-5.3-Flash") {
					t5WriteSuccess(w)
					return
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(codeArtsModelAccessError))
			})
			provider, accounts := newT5Provider(t, "u1")
			_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
				"model":    "GLM-5.2",
				"messages": t5Messages(t5UserMessage("hi")),
			}, ""))
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("OpenChat error = %v, want APIError", err)
			}
			u1 := accounts["u1"]
			if u1.State.Disabled || u1.State.CoolUntil != 0 || u1.State.ErrCount != 0 {
				t.Fatalf("model error penalized the whole account: %+v", u1.State)
			}
			if reason, ok := u1.ModelUnusable("glm-5.2", time.Now()); !ok || reason == "" {
				t.Fatalf("model not marked unusable: %q/%v", reason, ok)
			}
			// A sibling model still works on the same account.
			stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
				"model":    "GLM-5.3-Flash",
				"messages": t5Messages(t5UserMessage("hi")),
			}, ""))
			if err != nil {
				t.Fatalf("sibling model OpenChat: %v", err)
			}
			_ = t5CollectFrames(t, stream)
			if reason, ok := u1.ModelUnusable("glm-5.2", time.Now()); !ok {
				t.Fatalf("sibling success cleared the marked model: %q", reason)
			}
		})
	}
}

// Once every catalog-capable account is explicitly model-unusable, the next
// request fails fast with a readable reason and no upstream call.
func TestModelUnusableAllAccountsExcluded(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(codeArtsModelAccessError))
	})
	provider, accounts := newT5Provider(t, "u1", "u2")
	_, firstErr := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if firstErr == nil {
		t.Fatal("first OpenChat unexpectedly succeeded")
	}
	markTime := time.Now()
	for _, uid := range []string{"u1", "u2"} {
		if reason, ok := accounts[uid].ModelUnusable("glm-5.2", markTime); !ok || reason == "" {
			t.Fatalf("%s not marked after first request: %q", uid, reason)
		}
	}
	calls := fake.callCount()
	_, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err == nil {
		t.Fatal("second OpenChat unexpectedly succeeded")
	}
	if !strings.Contains(err.Error(), "无此模型权限") {
		t.Fatalf("error lacks model-permission context: %v", err)
	}
	if fake.callCount() != calls {
		t.Fatalf("upstream calls = %d, want %d (no retry loop)", fake.callCount(), calls)
	}
}

// A model missing from every account catalog keeps the v1 candidate fallback:
// capability narrows the pool only when some catalog claims the model, so the
// request still dispatches even though no catalog lists it.
func TestModelUnusableKeepsCatalogFallback(t *testing.T) {
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		t5WriteSuccess(w)
	})
	provider, _ := newT5Provider(t, "u1")
	// The t5 fixture catalog lists GLM-5.2 / GLM-5.3-Flash / Qwen3-VL-235B;
	// DeepSeek-V4.1-Flash is in none of them, so the unavailability table has
	// nothing to say and the candidate fallback must apply.
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "DeepSeek-V4.1-Flash",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = t5CollectFrames(t, stream)
	if fake.callCount() != 1 {
		t.Fatalf("calls = %d, want 1", fake.callCount())
	}
}

// A successful call must clear a mark recorded concurrently by another
// request while this one was already in flight — the race the success-branch
// MarkModelUsable exists for.
func TestModelUnusableClearedByConcurrentSuccess(t *testing.T) {
	var accounts map[string]*Account
	fake, _ := newT5Fake(t, func(w http.ResponseWriter, r *http.Request, call int) {
		// Another request hits the permission error and marks the pair while
		// this request is already talking to the upstream.
		accounts["u1"].MarkModelUnusable("GLM-5.2", "当前账号无权调用该模型", modelUnusableTTL, time.Now())
		t5WriteSuccess(w)
	})
	provider, accounts := newT5Provider(t, "u1")
	stream, err := provider.OpenChat(context.Background(), t5Request(t, map[string]any{
		"model":    "GLM-5.2",
		"messages": t5Messages(t5UserMessage("hi")),
	}, ""))
	if err != nil {
		t.Fatalf("OpenChat: %v", err)
	}
	_ = t5CollectFrames(t, stream)
	if reason, ok := accounts["u1"].ModelUnusable("glm-5.2", time.Now()); ok {
		t.Fatalf("concurrent mark survived the success: %q", reason)
	}
	if fake.callCount() != 1 {
		t.Fatalf("calls = %d, want 1", fake.callCount())
	}
}

func TestModelUnusableSkipsMarkedModelWithoutCatalog(t *testing.T) {
	provider, accounts := newT5Provider(t, "u1", "u2")
	now := time.Now()
	for _, uid := range []string{"u1", "u2"} {
		accounts[uid].MarkModelUnusable("DeepSeek-V4.1-Flash", "当前账号无权调用该模型", modelUnusableTTL, now)
	}
	if _, err := provider.Pool().Pick("DeepSeek-V4.1-Flash", "", nil); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("Pick error = %v, want ErrNoAccount for a model marked unusable on every account", err)
	}
}

func TestPickSkipsModelUnusable(t *testing.T) {
	provider, accounts := newT5Provider(t, "u1", "u2")
	now := time.Now()
	accounts["u1"].MarkModelUnusable("glm-5.2", "当前账号无权调用该模型", modelUnusableTTL, now)
	picked, err := provider.Pool().Pick("GLM-5.2", "", nil)
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	pickedUID, _ := picked.currentUID()
	if picked == nil || pickedUID != "u2" {
		t.Fatalf("Pick returned %v, want u2", pickedUID)
	}
	accounts["u2"].MarkModelUnusable("glm-5.2", "当前账号无权调用该模型", modelUnusableTTL, now)
	if _, err := provider.Pool().Pick("GLM-5.2", "", nil); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("Pick error = %v, want ErrNoAccount", err)
	}
}
