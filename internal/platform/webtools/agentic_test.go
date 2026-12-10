package webtools

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

type fakeAgenticProvider struct {
	sse   string
	err   error
	delay time.Duration
	got   providers.AgenticSearchRequest
	calls int32
}

func (f *fakeAgenticProvider) OpenAgenticSearch(ctx context.Context, req providers.AgenticSearchRequest) (providers.AgenticSearchStream, error) {
	atomic.AddInt32(&f.calls, 1)
	f.got = req
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return providers.AgenticSearchStream{}, ctx.Err()
		}
	}
	if f.err != nil {
		return providers.AgenticSearchStream{}, f.err
	}
	return providers.AgenticSearchStream{
		Body:    io.NopCloser(strings.NewReader(f.sse)),
		Account: "u1",
	}, nil
}

func agenticTestProvider(fake *fakeAgenticProvider) *AgenticProvider {
	return &AgenticProvider{
		Resolve: func(string) providers.AgenticSearchProvider { return fake },
	}
}

func agenticSSE(content string) string {
	return "event: ping\ndata: keep-alive\n\n" +
		"event: done\ndata: {\"synthesis\":{\"content\":" + quoteJSON(content) + "}}\n\n"
}

func quoteJSON(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + replacer.Replace(value) + `"`
}

func TestAgenticSSEFrames(t *testing.T) {
	cases := map[string]string{
		"lf":        "event: done\ndata: {\"synthesis\":{\"content\":\"lf\"}}\n\n",
		"crlf":      "event: done\r\ndata: {\"synthesis\":{\"content\":\"crlf\"}}\r\n\r\n",
		"mixed":     "event: done\r\ndata: {\"synthesis\":{\"content\":\"mixed\"}}\n\r\n",
		"multiline": "event: done\ndata: {\"synthesis\":\ndata: {\"content\":\"multi\"}}\n\n",
	}
	want := map[string]string{"lf": "lf", "crlf": "crlf", "mixed": "mixed", "multiline": "multi"}
	for name, body := range cases {
		got, err := parseAgenticSSE(strings.NewReader(body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != want[name] {
			t.Fatalf("%s: got %q want %q", name, got, want[name])
		}
	}
}

func TestAgenticFirstDoneFrameWins(t *testing.T) {
	body := "event: done\ndata: {\"synthesis\":{\"content\":\"first\"}}\n\n" +
		"event: done\ndata: {\"synthesis\":{\"content\":\"second\"}}\n\n"
	got, err := parseAgenticSSE(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if got != "first" {
		t.Fatalf("got %q, want the first valid synthesis", got)
	}
}

type agenticErrorAfterReader struct {
	body string
	done bool
}

func (r *agenticErrorAfterReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		n := copy(p, r.body)
		return n, nil
	}
	return 0, errors.New("keep-alive read failed")
}

func TestAgenticReturnsSynthesisBeforeLaterReadError(t *testing.T) {
	reader := &agenticErrorAfterReader{body: agenticSSE("survives")}
	got, err := parseAgenticSSE(reader)
	if err != nil {
		t.Fatalf("read error after done discarded the synthesis: %v", err)
	}
	if got != "survives" {
		t.Fatalf("got %q, want survives", got)
	}
}

func TestAgenticEmptySynthesisWaitsForLaterFrame(t *testing.T) {
	body := "event: done\ndata: {\"synthesis\":{\"content\":\"\"}}\n\n" +
		"event: done\ndata: {\"synthesis\":{\"content\":\"later\"}}\n\n"
	got, err := parseAgenticSSE(strings.NewReader(body))
	if err != nil || got != "later" {
		t.Fatalf("got %q, err %v", got, err)
	}
}

func TestAgenticNoSynthesis(t *testing.T) {
	if _, err := parseAgenticSSE(strings.NewReader("event: ping\ndata: hi\n\n")); err == nil {
		t.Fatal("expected an error for an SSE stream without a synthesis")
	}
}

func TestAgenticCleansSelectedRefs(t *testing.T) {
	raw := "before<selected-refs mode='inline'>HIDDEN</selected-refs>after"
	if got := cleanAgenticSynthesis(raw); got != "beforeafter" {
		t.Fatalf("got %q", got)
	}
	if got := cleanAgenticSynthesis("a</selected-refs>b"); got != "ab" {
		t.Fatalf("orphan tag: got %q", got)
	}
	if got := cleanAgenticSynthesis("  spaced  "); got != "spaced" {
		t.Fatalf("trim: got %q", got)
	}
}

func TestAgenticSources(t *testing.T) {
	text := "See [Wiki](https://zh.wikipedia.org/wiki/中文_(bar)) and " +
		"https://example.com/a。下一句中文继续。 Also https://example.com/a"
	sources := extractAgenticSources(text)
	if len(sources) != 2 {
		t.Fatalf("sources = %#v", sources)
	}
	if sources[0].URL != "https://zh.wikipedia.org/wiki/中文_(bar)" || sources[0].Title != "Wiki" {
		t.Fatalf("markdown source = %#v", sources[0])
	}
	if sources[1].URL != "https://example.com/a" {
		t.Fatalf("bare source = %#v", sources[1])
	}
	many := strings.Join(func() []string {
		out := make([]string, 30)
		for i := range out {
			out[i] = "https://s" + itoa(i) + ".test/a"
		}
		return out
	}(), " ")
	if got := len(extractAgenticSources(many)); got != maxAgenticSources {
		t.Fatalf("cap = %d", got)
	}
}

func TestAgenticSearchMapsResultShape(t *testing.T) {
	fake := &fakeAgenticProvider{sse: agenticSSE(
		"Summary with [A](https://a.test/1) and https://b.test/2")}
	provider := agenticTestProvider(fake)
	ctx := WithSearchScope(context.Background(), "intl", []string{"u1"})

	text, err := provider.Search(ctx, "agentic query", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Search results for: agentic query") {
		t.Fatalf("missing header: %q", text)
	}
	sources := Sources(text)
	if len(sources) != 2 || sources[0].URL != "https://a.test/1" || sources[1].URL != "https://b.test/2" {
		t.Fatalf("sources = %#v (%q)", sources, text)
	}
	if !strings.Contains(text, "Summary with") {
		t.Fatalf("synthesis missing: %q", text)
	}
	if fake.got.Realm != "intl" || len(fake.got.AllowedAccounts) != 1 || fake.got.AllowedAccounts[0] != "u1" {
		t.Fatalf("request scope = %#v", fake.got)
	}
	if fake.got.Query != "agentic query" {
		t.Fatalf("query = %q", fake.got.Query)
	}
}

func TestAgenticSearchWithoutSources(t *testing.T) {
	fake := &fakeAgenticProvider{sse: agenticSSE("Plain synthesis without links")}
	provider := agenticTestProvider(fake)
	text, err := provider.Search(context.Background(), "plain query", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Plain synthesis without links") {
		t.Fatalf("synthesis missing: %q", text)
	}
	if len(Sources(text)) != 0 {
		t.Fatalf("fabricated sources: %#v", Sources(text))
	}
}

func TestAgenticBackendActiveWithoutLocalTools(t *testing.T) {
	disabled := func() bool { return false }
	service := New()
	service.Enabled = disabled
	service.Backend = func() string { return "local" }
	if service.Active() {
		t.Fatal("local backend with local tools off must stay inactive")
	}
	service.Backend = func() string { return "agentic" }
	service.Agentic = agenticTestProvider(&fakeAgenticProvider{})
	if !service.Active() {
		t.Fatal("agentic backend must activate without local_web_tools")
	}
	service.Agentic = nil
	if service.Active() {
		t.Fatal("agentic backend without a provider must stay inactive")
	}
}

func TestAgenticSearchSingleFlight(t *testing.T) {
	fake := &fakeAgenticProvider{sse: agenticSSE("shared"), delay: 50 * time.Millisecond}
	service := New()
	service.Backend = func() string { return "agentic" }
	service.Agentic = agenticTestProvider(fake)
	service.Enabled = func() bool { return false }

	results := make(chan string, 2)
	for i := 0; i < 2; i++ {
		go func() {
			results <- service.Search(context.Background(), "same query", 3)
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case text := <-results:
			if !strings.Contains(text, "shared") {
				t.Fatalf("result = %q", text)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out")
		}
	}
	if got := atomic.LoadInt32(&fake.calls); got != 1 {
		t.Fatalf("agentic upstream calls = %d, want one shared flight", got)
	}
}

func TestAgenticDisabledBackendKeepsLocal(t *testing.T) {
	var bingCalls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&bingCalls, 1)
		io.WriteString(w, `<html><body>
<li class="b_algo"><h2><a href="https://local.test/a">Local A</a></h2><p>Local snippet</p></li>
</body></html>`)
	}))
	defer server.Close()

	fake := &fakeAgenticProvider{sse: agenticSSE("should not run")}
	service := New()
	service.AllowPrivate = true
	service.MinInterval = 0
	service.SearchBudget = 5 * time.Second
	service.Engines = []string{"bing"}
	service.EngineURLs = map[string]string{"bing": server.URL + "/bing?q=%s"}
	service.Backend = func() string { return "local" }
	service.Agentic = agenticTestProvider(fake)

	text := service.Search(context.Background(), "golang testing", 5)
	if !strings.Contains(text, "Local A") {
		t.Fatalf("local result missing: %q", text)
	}
	if atomic.LoadInt32(&fake.calls) != 0 {
		t.Fatal("agentic provider ran while the backend was local")
	}
	if atomic.LoadInt32(&bingCalls) != 1 {
		t.Fatalf("bing calls = %d", bingCalls)
	}
}

func TestAgenticEnabledBackendUsesUpstream(t *testing.T) {
	fake := &fakeAgenticProvider{sse: agenticSSE("Agentic answer [A](https://a.test/1)")}
	service := New()
	service.MinInterval = 0
	service.SearchBudget = 5 * time.Second
	service.Backend = func() string { return "agentic" }
	service.Agentic = agenticTestProvider(fake)
	service.Engines = []string{"bing"}
	service.EngineURLs = map[string]string{"bing": "http://127.0.0.1:1/bing?q=%s"}

	ctx := WithSearchScope(context.Background(), "cn", []string{"u9"})
	text := service.Search(ctx, "agentic query", 5)
	if !strings.Contains(text, "Agentic answer") {
		t.Fatalf("agentic result missing: %q", text)
	}
	if fake.got.Realm != "cn" || len(fake.got.AllowedAccounts) != 1 || fake.got.AllowedAccounts[0] != "u9" {
		t.Fatalf("request scope = %#v", fake.got)
	}
}

func TestAgentic429And5xxFallBackToLocal(t *testing.T) {
	for _, upstreamErr := range []error{
		errors.New("agentic search upstream HTTP 429"),
		errors.New("agentic search upstream HTTP 502"),
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `<html><body>
<li class="b_algo"><h2><a href="https://local.test/a">Local A</a></h2><p>Local snippet</p></li>
</body></html>`)
		}))
		fake := &fakeAgenticProvider{err: upstreamErr}
		service := New()
		service.AllowPrivate = true
		service.MinInterval = 0
		service.SearchBudget = 5 * time.Second
		service.Engines = []string{"bing"}
		service.EngineURLs = map[string]string{"bing": server.URL + "/bing?q=%s"}
		service.Backend = func() string { return "agentic" }
		service.Agentic = agenticTestProvider(fake)

		text := service.Search(context.Background(), "golang testing", 5)
		server.Close()
		if !strings.Contains(text, "Local A") {
			t.Fatalf("%v: local fallback missing: %q", upstreamErr, text)
		}
	}
}

func TestAgenticTimeoutBounds(t *testing.T) {
	if got := (&AgenticProvider{}).timeout(); got != 120*time.Second {
		t.Fatalf("default timeout = %v", got)
	}
	if got := (&AgenticProvider{Timeout: time.Hour}).timeout(); got != 300*time.Second {
		t.Fatalf("capped timeout = %v", got)
	}

	fake := &fakeAgenticProvider{delay: 5 * time.Second, sse: agenticSSE("late")}
	provider := agenticTestProvider(fake)
	provider.Timeout = 40 * time.Millisecond
	started := time.Now()
	_, err := provider.Search(context.Background(), "slow query", 5)
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("timeout not bounded: %v", elapsed)
	}
}

func TestAgenticNoProviderFallsBack(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<html><body>
<li class="b_algo"><h2><a href="https://local.test/a">Local A</a></h2><p>Local snippet</p></li>
</body></html>`)
	}))
	defer server.Close()

	service := New()
	service.AllowPrivate = true
	service.MinInterval = 0
	service.SearchBudget = 5 * time.Second
	service.Engines = []string{"bing"}
	service.EngineURLs = map[string]string{"bing": server.URL + "/bing?q=%s"}
	service.Backend = func() string { return "agentic" }
	service.Agentic = &AgenticProvider{
		Resolve: func(string) providers.AgenticSearchProvider { return nil },
	}

	text := service.Search(context.Background(), "golang testing", 5)
	if !strings.Contains(text, "Local A") {
		t.Fatalf("local fallback missing: %q", text)
	}
}
