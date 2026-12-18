package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

func chatRequestIsStream(req providers.ChatRequest) bool {
	if req.Stream {
		return true
	}
	raw, ok := req.Raw["stream"]
	if !ok || len(raw) == 0 {
		return false
	}
	var stream bool
	if err := json.Unmarshal(raw, &stream); err != nil {
		return false
	}
	return stream
}

func chatStreamTimeoutsFor(cfg Config, req providers.ChatRequest, model, effort string) chatStreamTimeouts {
	bodySeconds := cfg.ResolveBodyTimeout(model, effort)
	bodyTimeout := time.Duration(bodySeconds) * time.Second
	if bodySeconds < minBodyTimeoutSeconds || bodySeconds > maxBodyTimeoutSeconds {
		bodySeconds = defaultBodyTimeoutSeconds
		bodyTimeout = time.Duration(bodySeconds) * time.Second
	}

	streaming := chatRequestIsStream(req)
	idle := chatIdleTimeout(cfg)
	idleIsBody := false
	messageSeconds := 0
	if cfg.BodyTimeoutConfigured() {
		idle = bodyTimeout
		idleIsBody = true
		messageSeconds = bodySeconds
	}
	timeouts := chatStreamTimeouts{
		idle:               idle,
		idleIsBodyTimeout:  idleIsBody,
		bodyTimeoutSeconds: messageSeconds,
	}
	if !streaming {
		timeouts.totalBudget = bodyTimeout
		timeouts.bodyTimeoutSeconds = bodySeconds
	}
	return timeouts
}

func isChatBodyTimeoutError(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr != nil && apiErr.Timeout
}

type chatRetryState struct {
	provider             *Provider
	ctx                  context.Context
	cfg                  Config
	req                  providers.ChatRequest
	model                string
	baseBody             map[string]any
	turnRequestID        string
	vscodeConversationID string
	refreshed            map[string]bool
	route                providers.AffinityRoute
	policy               providers.AffinityPolicy
	blocked              map[string]bool
	streaming            bool
}

func (p *Provider) wrapChatRetryStream(
	ctx context.Context,
	cfg Config,
	req providers.ChatRequest,
	model string,
	stream *chatStream,
	account *Account,
	route providers.AffinityRoute,
	policy providers.AffinityPolicy,
	blocked map[string]bool,
	turnRequestID, vscodeConversationID string,
	refreshed map[string]bool,
) providers.ChatStream {
	if stream == nil {
		return nil
	}
	baseBody := stream.retryBody
	if baseBody == nil {
		baseBody = map[string]any{}
	}
	state := &chatRetryState{
		provider:             p,
		ctx:                  ctx,
		cfg:                  cfg,
		req:                  req,
		model:                model,
		baseBody:             baseBody,
		turnRequestID:        turnRequestID,
		vscodeConversationID: vscodeConversationID,
		refreshed:            refreshed,
		route:                route,
		policy:               policy,
		blocked:              cloneExclude(blocked),
		streaming:            chatRequestIsStream(req),
	}
	return &retryingChatStream{
		state:          state,
		current:        stream,
		currentAccount: account,
	}
}

func (st *chatRetryState) prepareAccount(ctx context.Context, account *Account) (*chatStream, error) {
	if st == nil || st.provider == nil || account == nil {
		return nil, errors.New("workbuddy: retry account unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pool := st.provider.Pool()
	if pool == nil {
		return nil, errors.New("workbuddy: retry pool unavailable")
	}
	if !pool.Acquire(account) {
		return nil, errors.New("workbuddy: retry account busy")
	}
	if err := st.provider.EnsureToken(ctx, account); err != nil {
		pool.Release(account)
		return nil, err
	}
	stream, err := st.provider.sendChatWithAuthRetry(
		ctx, account, st.baseBody, st.model, st.req, st.cfg,
		st.turnRequestID, st.vscodeConversationID, st.refreshed,
	)
	if err != nil || stream == nil {
		pool.Release(account)
		if err != nil {
			return nil, err
		}
		return nil, errors.New("workbuddy: retry stream unavailable")
	}
	stream.affinity = st.route.Diagnostics(st.policy, account.UID())
	_ = pool.NoteSuccess(account, st.model)
	if !st.route.Rotate {
		pool.BindSession(st.req.SessionKey, account.UID())
	}
	return stream, nil
}

func (st *chatRetryState) openSameAccount(ctx context.Context, account *Account) (*chatStream, error) {
	return st.prepareAccount(ctx, account)
}

func (st *chatRetryState) openOtherAccount(ctx context.Context, current *Account) (*chatStream, *Account, error) {
	if st == nil || st.provider == nil {
		return nil, nil, errors.New("workbuddy: retry provider unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	pool := st.provider.Pool()
	if pool == nil {
		return nil, nil, errors.New("workbuddy: retry pool unavailable")
	}
	exclude := cloneExclude(st.blocked)
	if current != nil {
		if uid := strings.TrimSpace(current.UID()); uid != "" {
			exclude[uid] = true
		}
	}
	account, err := pool.Pick(st.model, st.req.SessionKey, exclude, st.policy)
	if err != nil && len(st.policy.Cohort) > 0 {
		// A sticky/cohort policy may contain only the timed-out account. The
		// timeout stage still gets one attempt on another eligible account.
		relaxed := st.policy
		relaxed.Cohort = nil
		account, err = pool.Pick(st.model, st.req.SessionKey, exclude, relaxed)
	}
	if err != nil {
		return nil, nil, err
	}
	stream, err := st.prepareAccount(ctx, account)
	if err != nil {
		return nil, nil, err
	}
	return stream, account, nil
}

// retryingChatStream implements upstream #103's two-stage retry around one
// WorkBuddy stream: on a response-body timeout with no client-visible content,
// retry the same account/model once, then another account with the same model
// once. Non-stream responses buffer the current attempt so a retry discards
// partial upstream frames before the API writes any response bytes.
type retryingChatStream struct {
	state *chatRetryState

	mu             sync.Mutex
	current        *chatStream
	currentAccount *Account
	stage          int // 0 initial, 1 same-account retried, 2 other-account retried
	autoRetry      bool
	contentEmitted bool

	buffered        [][]byte
	bufferIndex     int
	nonstreamLoaded bool
	closed          bool
}

func (s *retryingChatStream) Next() ([]byte, error) {
	if s == nil {
		return nil, io.EOF
	}
	if s.state != nil && !s.state.streaming {
		return s.nextNonStream()
	}
	return s.nextStream()
}

func (s *retryingChatStream) nextStream() ([]byte, error) {
	for {
		current := s.currentStream()
		if current == nil {
			return nil, io.EOF
		}
		frame, err := current.Next()
		if err == nil {
			if len(frame) > 0 && !s.hasContentEmitted() &&
				(chatFrameHasContent(frame) || chatFrameIsDone(frame)) {
				s.markContentEmitted()
			}
			return frame, nil
		}
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		if isChatBodyTimeoutError(err) && !s.hasContentEmitted() {
			if next, account, ok := s.retryAfterTimeout(); ok {
				s.setCurrent(next, account)
				continue
			}
		}
		return nil, err
	}
}

func (s *retryingChatStream) nextNonStream() ([]byte, error) {
	if !s.isNonStreamLoaded() {
		if err := s.fillNonStream(); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bufferIndex < len(s.buffered) {
		frame := s.buffered[s.bufferIndex]
		s.bufferIndex++
		return frame, nil
	}
	return nil, io.EOF
}

func (s *retryingChatStream) fillNonStream() error {
	sawDone := false
	for {
		current := s.currentStream()
		if current == nil {
			s.markNonStreamLoaded()
			return nil
		}
		frame, err := current.Next()
		if err == nil {
			if len(frame) > 0 {
				s.mu.Lock()
				s.buffered = append(s.buffered, frame)
				s.mu.Unlock()
				if chatFrameIsDone(frame) {
					sawDone = true
				}
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			s.markNonStreamLoaded()
			return nil
		}
		if isChatBodyTimeoutError(err) {
			if sawDone {
				// The response already reached [DONE]. A stall in trailing
				// post-DONE frames must not retry or discard the completed
				// response; stop reading and hand back what was buffered.
				s.closeCurrent()
				s.markNonStreamLoaded()
				return nil
			}
			if next, account, ok := s.retryAfterTimeout(); ok {
				s.mu.Lock()
				s.buffered = nil
				s.bufferIndex = 0
				s.mu.Unlock()
				sawDone = false
				s.setCurrent(next, account)
				continue
			}
		}
		return err
	}
}

func (s *retryingChatStream) retryAfterTimeout() (*chatStream, *Account, bool) {
	s.mu.Lock()
	stage := s.stage
	currentAccount := s.currentAccount
	s.mu.Unlock()

	if stage == 0 {
		s.mu.Lock()
		s.stage = 1
		s.mu.Unlock()
		s.closeCurrent()
		if currentAccount != nil {
			if next, err := s.state.openSameAccount(s.state.ctx, currentAccount); err == nil && next != nil {
				s.markAutoRetry()
				return next, currentAccount, true
			}
		}
		stage = 1
	}
	if stage <= 1 {
		s.mu.Lock()
		s.stage = 2
		s.mu.Unlock()
		s.closeCurrent()
		if next, account, err := s.state.openOtherAccount(s.state.ctx, currentAccount); err == nil && next != nil {
			s.markAutoRetry()
			return next, account, true
		}
	}
	return nil, nil, false
}

func (s *retryingChatStream) markAutoRetry() {
	s.mu.Lock()
	s.autoRetry = true
	s.mu.Unlock()
}

func (s *retryingChatStream) closeCurrent() {
	current := s.currentStream()
	if current != nil {
		_ = current.Close()
	}
}

func (s *retryingChatStream) currentStream() *chatStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *retryingChatStream) setCurrent(stream *chatStream, account *Account) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		if stream != nil {
			_ = stream.Close()
		}
		return
	}
	s.current = stream
	s.currentAccount = account
}

func (s *retryingChatStream) hasContentEmitted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contentEmitted
}

func (s *retryingChatStream) markContentEmitted() {
	s.mu.Lock()
	s.contentEmitted = true
	s.mu.Unlock()
}

func (s *retryingChatStream) isNonStreamLoaded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nonstreamLoaded
}

func (s *retryingChatStream) markNonStreamLoaded() {
	s.mu.Lock()
	s.nonstreamLoaded = true
	s.mu.Unlock()
}

func (s *retryingChatStream) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	current := s.current
	s.mu.Unlock()
	if current != nil {
		return current.Close()
	}
	return nil
}

// StreamUsage forwards the current attempt's WorkBuddy usage and marks it when
// an automatic body-timeout retry happened.
func (s *retryingChatStream) StreamUsage() StreamUsage {
	if s == nil {
		return StreamUsage{}
	}
	s.mu.Lock()
	current := s.current
	autoRetry := s.autoRetry
	s.mu.Unlock()
	usage := StreamUsage{}
	if reporter, ok := interface{}(current).(StreamUsageReporter); ok {
		usage = reporter.StreamUsage()
	}
	if autoRetry {
		usage.AutoRetry = true
	}
	return usage
}

// UsageSnapshot forwards the provider-neutral attribution from the final
// attempt and adds the additive auto_retry marker.
func (s *retryingChatStream) UsageSnapshot() providers.UsageSnapshot {
	if s == nil {
		return providers.UsageSnapshot{}
	}
	s.mu.Lock()
	current := s.current
	autoRetry := s.autoRetry
	s.mu.Unlock()
	snapshot := providers.UsageSnapshot{}
	if reporter, ok := interface{}(current).(providers.UsageSnapshotReporter); ok {
		snapshot = reporter.UsageSnapshot()
	}
	if autoRetry {
		snapshot.AutoRetry = true
	}
	return snapshot
}

func chatFrameIsDone(frame []byte) bool {
	return strings.TrimSpace(streamSSEData(frame)) == "[DONE]"
}

func chatFrameHasContent(frame []byte) bool {
	data := strings.TrimSpace(streamSSEData(frame))
	if data == "" || data == "[DONE]" {
		return false
	}
	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.UseNumber()
	var chunk map[string]any
	if err := decoder.Decode(&chunk); err != nil || chunk == nil {
		return false
	}
	if chunk["error"] != nil {
		return false
	}
	choices, _ := chunk["choices"].([]any)
	for _, rawChoice := range choices {
		choice, ok := rawChoice.(map[string]any)
		if !ok {
			continue
		}
		delta, _ := choice["delta"].(map[string]any)
		if delta == nil {
			delta, _ = choice["message"].(map[string]any)
		}
		if delta != nil && chatDeltaHasVisibleContent(delta) {
			return true
		}
		if text, ok := choice["text"].(string); ok && text != "" {
			return true
		}
	}
	return false
}

// chatDeltaHasVisibleContent covers every delta field a client can observe.
// Reasoning/refusal/audio frames are already output, so a timeout after one
// must not trigger a retry that duplicates them.
func chatDeltaHasVisibleContent(delta map[string]any) bool {
	if delta == nil {
		return false
	}
	for _, key := range []string{"content", "reasoning_content", "reasoning", "refusal", "audio"} {
		if chatDeltaValueHasContent(delta[key]) {
			return true
		}
	}
	if calls, ok := delta["tool_calls"].([]any); ok && len(calls) > 0 {
		return true
	}
	if functionCall, ok := delta["function_call"].(map[string]any); ok && len(functionCall) > 0 {
		return true
	}
	return false
}

func chatDeltaValueHasContent(value any) bool {
	switch typed := value.(type) {
	case string:
		return typed != ""
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	default:
		return false
	}
}

var (
	_ providers.ChatStream            = (*retryingChatStream)(nil)
	_ providers.UsageSnapshotReporter = (*retryingChatStream)(nil)
	_ StreamUsageReporter             = (*retryingChatStream)(nil)
)
