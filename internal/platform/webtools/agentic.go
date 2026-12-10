package webtools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	// maxAgenticSources mirrors v1's source cap for one synthesis.
	maxAgenticSources = 20
	// maxAgenticTitleChars bounds one extracted markdown link title.
	maxAgenticTitleChars = 200
	// maxAgenticContentChars is v1's default synthesis cap.
	maxAgenticContentChars = 30000
	// maxAgenticBodyBytes bounds one SSE response before parsing.
	maxAgenticBodyBytes = 4 << 20
	// defaultAgenticTimeout and maxAgenticTimeout are v1's 120s/300s bounds.
	defaultAgenticTimeout = 120 * time.Second
	maxAgenticTimeout     = 300 * time.Second
)

var (
	errAgenticNoSynthesis = errors.New("agentic search returned no synthesis")
	errAgenticNoProvider  = errors.New("agentic search is not available for this realm")
)

var (
	agenticSelectedRefsOpen         = regexp.MustCompile(`(?i)<selected-refs\b[^>]*>`)
	agenticSelectedRefsCloseThrough = regexp.MustCompile(`(?is)^[\s\S]*?</selected-refs\s*>`)
	agenticSelectedRefsAnyTag       = regexp.MustCompile(`(?i)</?selected-refs\b[^>]*>`)
	agenticMarkdownLink             = regexp.MustCompile(`(?i)\[([^\]\n]{0,` + itoa(maxAgenticTitleChars) + `})\]\(\s*(https?://(?:[^()\s]|\([^()\s]*\))+)`)
	agenticBareLink                 = regexp.MustCompile(`(?i)https?://[^\s<>()\[\]{}"'\x{2018}\x{2019}\x{201c}\x{201d}\x{2026}\x{2013}\x{2014}\x{3000}-\x{303F}\x{3040}-\x{30FF}\x{3400}-\x{4DBF}\x{4E00}-\x{9FFF}\x{AC00}-\x{D7AF}\x{F900}-\x{FAFF}\x{FF00}-\x{FFEF}]+`)
	agenticTrailing                 = regexp.MustCompile("[.,;:'\"`*~|_\\\\\\]）、。，；：！？【】《》「」『』\u201c\u201d\u2018\u2019\u2026\u2014\u00b7>]+$")
)

// SearchScope is the request scope the API key already established for chat.
// It is passed through context so the web tools do not invent a second key or
// account lookup path.
type SearchScope struct {
	Realm           string
	AllowedAccounts []string
}

type searchScopeKey struct{}

// WithSearchScope attaches the request realm and API-key account allow-list to
// ctx. An empty realm or empty allow-list keeps its unrestricted meaning.
func WithSearchScope(ctx context.Context, realm string, allowed []string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, searchScopeKey{}, SearchScope{
		Realm:           strings.TrimSpace(realm),
		AllowedAccounts: append([]string(nil), allowed...),
	})
}

// SearchScopeFromContext returns the scope attached by WithSearchScope.
func SearchScopeFromContext(ctx context.Context) SearchScope {
	if ctx == nil {
		return SearchScope{}
	}
	scope, _ := ctx.Value(searchScopeKey{}).(SearchScope)
	scope.AllowedAccounts = append([]string(nil), scope.AllowedAccounts...)
	return scope
}

// AgenticProvider is the opt-in cloud search backend. It owns only SSE parsing,
// citation extraction and the web_search result shape; account selection,
// upstream authentication and cooldowns stay in the provider hook.
type AgenticProvider struct {
	// Providers resolves a realm to a provider that implements
	// providers.AgenticSearchProvider. NewAgenticProvider fills this from a
	// provider list; tests may set Resolve directly.
	Providers []providers.Provider
	Resolve   func(realm string) providers.AgenticSearchProvider
	// Timeout overrides the 120s default. Values above 300s are clamped.
	Timeout time.Duration
	// MaxContentChars overrides the 30000-character synthesis cap.
	MaxContentChars int
	Logger          func(string)
}

// NewAgenticProvider resolves the hook from the composed provider list.
func NewAgenticProvider(list []providers.Provider) *AgenticProvider {
	provider := &AgenticProvider{Providers: append([]providers.Provider(nil), list...)}
	provider.Resolve = func(realm string) providers.AgenticSearchProvider {
		for _, candidate := range provider.Providers {
			if candidate == nil {
				continue
			}
			if realm != "" && !strings.EqualFold(candidate.Realm(), realm) {
				continue
			}
			if hook, ok := candidate.(providers.AgenticSearchProvider); ok {
				return hook
			}
		}
		return nil
	}
	return provider
}

func (a *AgenticProvider) timeout() time.Duration {
	if a != nil && a.Timeout > 0 {
		if a.Timeout > maxAgenticTimeout {
			return maxAgenticTimeout
		}
		return a.Timeout
	}
	return defaultAgenticTimeout
}

func (a *AgenticProvider) maxContentChars() int {
	if a != nil && a.MaxContentChars > 0 {
		return a.MaxContentChars
	}
	return maxAgenticContentChars
}

func (a *AgenticProvider) resolve(realm string) providers.AgenticSearchProvider {
	if a == nil {
		return nil
	}
	if a.Resolve != nil {
		return a.Resolve(realm)
	}
	for _, candidate := range a.Providers {
		if candidate == nil {
			continue
		}
		if realm != "" && !strings.EqualFold(candidate.Realm(), realm) {
			continue
		}
		if hook, ok := candidate.(providers.AgenticSearchProvider); ok {
			return hook
		}
	}
	return nil
}

func (a *AgenticProvider) log(message string) {
	if a != nil && a.Logger != nil {
		a.Logger(message)
	}
}

// Search runs one agentic search and returns the existing web_search text
// shape. Any upstream or parsing failure is returned to the caller so the
// service can fall back to the local engines without fabricating sources.
func (a *AgenticProvider) Search(ctx context.Context, query string, numResults int) (string, error) {
	query = strings.TrimSpace(query)
	if len([]rune(query)) < 2 {
		return "", errors.New("agentic search needs a query of at least 2 characters")
	}
	scope := SearchScopeFromContext(ctx)
	hook := a.resolve(scope.Realm)
	if hook == nil {
		return "", errAgenticNoProvider
	}
	if numResults <= 0 {
		numResults = 5
	}
	if numResults > MaxResults {
		numResults = MaxResults
	}
	timeout := a.timeout()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stream, err := hook.OpenAgenticSearch(runCtx, providers.AgenticSearchRequest{
		Query:           query,
		Realm:           scope.Realm,
		AllowedAccounts: append([]string(nil), scope.AllowedAccounts...),
		Timeout:         timeout,
	})
	if err != nil {
		return "", err
	}
	if stream.Body == nil {
		return "", errors.New("agentic search returned no stream")
	}
	defer stream.Body.Close()

	synthesis, err := parseAgenticSSE(io.LimitReader(stream.Body, maxAgenticBodyBytes))
	if err != nil {
		return "", err
	}
	cleaned := cleanAgenticSynthesis(synthesis)
	if cleaned == "" {
		return "", errAgenticNoSynthesis
	}
	capped := capAgenticContent(cleaned, a.maxContentChars())
	sources := extractAgenticSources(cleaned)
	if len(sources) > numResults {
		sources = sources[:numResults]
	}
	note := "Source: WorkBuddy agentic search (synthesized answer with citations) - tell the user these results came from WorkBuddy agentic search."
	if len(sources) == 0 {
		return "Search results for: " + query + "\n[" + note + "]\n\n" + capped +
			"\n\nCite the sources you used at the end of your answer.", nil
	}
	rows := make([]engineResult, 0, len(sources))
	for index, source := range sources {
		title := strings.TrimSpace(source.Title)
		if title == "" {
			title = source.URL
		}
		snippet := ""
		// The synthesis is one document, not one snippet per citation. Keep it
		// on the first row only so the result does not grow with source count.
		if index == 0 {
			snippet = capped
		}
		rows = append(rows, engineResult{Title: title, URL: source.URL, Snippet: snippet})
	}
	a.log("webtools: search served by agentic")
	return formatResults(query, rows, note), nil
}

// parseAgenticSSE consumes the upstream stream incrementally and returns as
// soon as an `event: done` frame carries a non-empty synthesis. A keep-alive
// or later read error cannot discard an already-valid answer. Frames may use
// LF, CRLF, CR or mixed separators.
func parseAgenticSSE(reader io.Reader) (string, error) {
	if reader == nil {
		return "", errAgenticNoSynthesis
	}
	buffered := bufio.NewReaderSize(reader, 64*1024)
	var frame strings.Builder
	synthesis := ""

	consumeFrame := func() bool {
		event, data := parseAgenticFrame(frame.String())
		frame.Reset()
		if event != "done" || strings.TrimSpace(data) == "" {
			return false
		}
		var payload struct {
			Synthesis struct {
				Content string `json:"content"`
			} `json:"synthesis"`
		}
		if json.Unmarshal([]byte(data), &payload) != nil {
			return false
		}
		if payload.Synthesis.Content == "" {
			return false
		}
		synthesis = payload.Synthesis.Content
		return true
	}

	for {
		line, err := readAgenticLine(buffered)
		if err != nil {
			if line != "" {
				if frame.Len() > 0 {
					frame.WriteByte('\n')
				}
				frame.WriteString(line)
			}
			if consumeFrame() {
				return synthesis, nil
			}
			if strings.TrimSpace(synthesis) != "" {
				return synthesis, nil
			}
			if errors.Is(err, io.EOF) {
				break
			}
			return "", err
		}
		if line == "" {
			if consumeFrame() {
				return synthesis, nil
			}
			continue
		}
		if frame.Len() > 0 {
			frame.WriteByte('\n')
		}
		frame.WriteString(line)
	}
	if strings.TrimSpace(synthesis) == "" {
		return "", errAgenticNoSynthesis
	}
	return synthesis, nil
}

// readAgenticLine reads one SSE line, accepting LF, CRLF and bare CR as the
// terminator. A partial line before EOF is returned with io.EOF so the caller
// can still inspect it.
func readAgenticLine(reader *bufio.Reader) (string, error) {
	var builder strings.Builder
	for {
		char, err := reader.ReadByte()
		if err != nil {
			return builder.String(), err
		}
		switch char {
		case '\n':
			return builder.String(), nil
		case '\r':
			if next, err := reader.Peek(1); err == nil && next[0] == '\n' {
				_, _ = reader.ReadByte()
			}
			return builder.String(), nil
		default:
			builder.WriteByte(char)
		}
	}
}

func parseAgenticFrame(frame string) (string, string) {
	event := ""
	parts := []string{}
	for _, line := range strings.FieldsFunc(frame, func(r rune) bool {
		return r == '\n' || r == '\r'
	}) {
		switch {
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			payload := strings.TrimPrefix(line, "data:")
			if strings.HasPrefix(payload, " ") {
				payload = payload[1:]
			}
			parts = append(parts, payload)
		}
	}
	return event, strings.Join(parts, "")
}

// cleanAgenticSynthesis removes the desktop UI's `<selected-refs>` markers in
// one linear pass so an unclosed marker cannot trigger quadratic regex work.
func cleanAgenticSynthesis(content string) string {
	parts := agenticSelectedRefsOpen.Split(content, -1)
	var out strings.Builder
	out.WriteString(parts[0])
	for _, part := range parts[1:] {
		out.WriteString(agenticSelectedRefsCloseThrough.ReplaceAllString(part, ""))
	}
	return strings.TrimSpace(agenticSelectedRefsAnyTag.ReplaceAllString(out.String(), ""))
}

func capAgenticContent(content string, limit int) string {
	if limit <= 0 {
		return content
	}
	runes := []rune(content)
	if len(runes) <= limit {
		return content
	}
	return string(runes[:limit]) + "\n\n(WorkBuddy agentic search synthesis truncated at " +
		itoa(limit) + " characters; narrow the query for the full answer.)"
}

// extractAgenticSources pulls markdown and bare URLs out of a synthesis. It
// keeps paired parentheses in markdown links and stops bare links at CJK
// punctuation so Chinese prose is not swallowed into a URL.
func extractAgenticSources(content string) []Source {
	sources := []Source{}
	seen := map[string]bool{}
	consider := func(url, title string) {
		url = stripAgenticTrailing(url)
		if url == "" || !strings.HasPrefix(strings.ToLower(url), "http://") &&
			!strings.HasPrefix(strings.ToLower(url), "https://") {
			return
		}
		if seen[url] || len(sources) >= maxAgenticSources {
			return
		}
		seen[url] = true
		sources = append(sources, Source{Title: strings.TrimSpace(title), URL: url})
	}

	type span struct{ start, end int }
	spans := []span{}
	for _, match := range agenticMarkdownLink.FindAllStringSubmatchIndex(content, -1) {
		spans = append(spans, span{start: match[0], end: match[1]})
		consider(content[match[4]:match[5]], content[match[2]:match[3]])
	}
	insideLink := func(index int) bool {
		for _, item := range spans {
			if index >= item.start && index < item.end {
				return true
			}
		}
		return false
	}
	for _, match := range agenticBareLink.FindAllStringIndex(content, -1) {
		if insideLink(match[0]) {
			continue
		}
		consider(content[match[0]:match[1]], "")
	}
	return sources
}

func stripAgenticTrailing(value string) string {
	out := strings.TrimSpace(value)
	for {
		trimmed := agenticTrailing.ReplaceAllString(out, "")
		if trimmed == out {
			break
		}
		out = trimmed
	}
	for strings.Count(out, ")") > strings.Count(out, "(") && strings.HasSuffix(out, ")") {
		out = strings.TrimSuffix(out, ")")
		out = agenticTrailing.ReplaceAllString(out, "")
	}
	return out
}
