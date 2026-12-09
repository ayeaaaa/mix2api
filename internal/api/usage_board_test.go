package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func decodeBoard(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("board status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var body map[string]any
	decoder := json.NewDecoder(strings.NewReader(recorder.Body.String()))
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func boardAnalyticsTokens(t *testing.T, body map[string]any) float64 {
	t.Helper()
	analytics, ok := body["analytics"].(map[string]any)
	if !ok {
		t.Fatalf("board analytics missing: %#v", body)
	}
	all, ok := analytics["all_time"].(map[string]any)
	if !ok {
		t.Fatalf("board analytics all_time missing: %#v", analytics)
	}
	value, ok := all["total_tokens"].(json.Number)
	if !ok {
		t.Fatalf("total_tokens = %#v", all["total_tokens"])
	}
	number, err := value.Float64()
	if err != nil {
		t.Fatal(err)
	}
	return number
}

func TestUsageBoardRealm(t *testing.T) {
	service := usageTestService(t)
	now := service.Now()
	for _, row := range []map[string]any{
		{
			"at": float64(now.Unix()), "model": "cn-model", "realm": "cn",
			"account": "a", "key": "k1", "outcome": "completed", "kind": "chat",
			"prompt_tokens": 200, "completion_tokens": 20, "total_tokens": 220,
		},
		{
			"at": float64(now.Unix()), "model": "ca-model", "realm": "codearts",
			"account": "a", "key": "k1", "outcome": "completed", "kind": "chat",
			"prompt_tokens": 300, "completion_tokens": 30, "total_tokens": 330,
		},
	} {
		if err := service.Store.Append(row); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	NewUsageHandlers(service, nil).Register(mux)

	cn := perform(t, mux, "/usage/board?realm=cn")
	cnBody := decodeBoard(t, cn)
	if cnBody["realm"] != "cn" {
		t.Fatalf("cn realm = %#v", cnBody["realm"])
	}
	if got := boardAnalyticsTokens(t, cnBody); got != 220 {
		t.Fatalf("cn tokens = %v", got)
	}

	intl := perform(t, mux, "/usage/board?realm=intl")
	intlBody := decodeBoard(t, intl)
	if intlBody["realm"] != "intl" {
		t.Fatalf("intl realm = %#v", intlBody["realm"])
	}
	if got := boardAnalyticsTokens(t, intlBody); got != 330 {
		t.Fatalf("intl tokens = %v", got)
	}

	all := perform(t, mux, "/usage/board?realm=all")
	allBody := decodeBoard(t, all)
	if allBody["realm"] != "all" {
		t.Fatalf("all realm = %#v", allBody["realm"])
	}
	if got := boardAnalyticsTokens(t, allBody); got != 880 {
		t.Fatalf("all tokens = %v", got)
	}

	// An unknown realm is ignored, not turned into an empty filter.
	bogus := perform(t, mux, "/usage/board?realm=not-a-realm")
	bogusBody := decodeBoard(t, bogus)
	if bogusBody["realm"] != "all" {
		t.Fatalf("invalid realm was not ignored: %#v", bogusBody["realm"])
	}
	if got := boardAnalyticsTokens(t, bogusBody); got != 880 {
		t.Fatalf("invalid realm tokens = %v", got)
	}

	// Per-(range, realm) cache: repeat hits keep the validator, other
	// dimensions never share it.
	cnAgain := perform(t, mux, "/usage/board?realm=cn")
	if cn.Header().Get("ETag") == "" || cn.Header().Get("ETag") != cnAgain.Header().Get("ETag") {
		t.Fatalf("board ETag not stable for one (range,realm): %q vs %q",
			cn.Header().Get("ETag"), cnAgain.Header().Get("ETag"))
	}
	if cn.Header().Get("ETag") == intl.Header().Get("ETag") {
		t.Fatal("different realms shared one board ETag")
	}
	cnWeek := perform(t, mux, "/usage/board?realm=cn&range=week")
	if cn.Header().Get("ETag") == cnWeek.Header().Get("ETag") {
		t.Fatal("different ranges shared one board ETag")
	}
	if !strings.Contains(cn.Body.String(), `"series"`) {
		t.Fatalf("board payload has no series: %s", cn.Body.String())
	}
}
