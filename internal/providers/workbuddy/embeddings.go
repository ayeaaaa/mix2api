package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	embeddingsPath       = "/v2/embeddings"
	embeddingModelBGE    = "bge-m3"
	embeddingsBodyLimit  = 16 << 20
	embeddingsMaxAttempt = 3
)

// Embeddings calls the WorkBuddy embeddings endpoint with the same account
// pool, credential refresh and upstream headers as chat. The endpoint uses the
// chat base and returns OpenAI-shaped data; the API layer fills the missing
// object/index fields before exposing it.
func (p *Provider) Embeddings(ctx context.Context, req providers.EmbeddingRequest) (providers.EmbeddingResponse, error) {
	if p == nil {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 503, Type: "server_error", Code: "unavailable", Message: "WorkBuddy provider is unavailable"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return providers.EmbeddingResponse{}, err
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = embeddingModelBGE
	}
	if len(req.Input) == 0 {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 400, Type: "invalid_request_error", Code: "invalid_input", Message: "input is required"}
	}
	cfg := p.refreshChatConfig()
	if !cfg.Enabled {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 400, Type: "invalid_request_error", Code: "disabled", Message: "WorkBuddy provider is disabled"}
	}
	pool := p.Pool()
	if pool == nil {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 503, Type: "server_error", Code: "no_pool", Message: "WorkBuddy account pool is unavailable"}
	}
	accounts := pool.Accounts()
	exclude := cloneExclude(blockedAccounts(accounts, req.AllowedAccounts))
	var lastErr error
	for attempt := 0; attempt < embeddingsMaxAttempt; attempt++ {
		if err := ctx.Err(); err != nil {
			return providers.EmbeddingResponse{}, err
		}
		account, err := pool.Pick(model, "", exclude)
		if err != nil {
			break
		}
		uid := accountUID(account)
		if uid == "" || !pool.Acquire(account) {
			if uid != "" {
				exclude[uid] = true
			}
			continue
		}
		if err := p.EnsureToken(ctx, account); err != nil {
			pool.Release(account)
			exclude[uid] = true
			lastErr = err
			continue
		}
		response, err := p.embeddingRequest(ctx, account, model, req.Input, cfg)
		pool.Release(account)
		if err == nil {
			_ = pool.NoteSuccess(account, model)
			return response, nil
		}
		lastErr = err
		var embedErr *providers.EmbeddingError
		if !errors.As(err, &embedErr) {
			exclude[uid] = true
			continue
		}
		// Model/input errors are identical for every credential: fail fast
		// instead of burning the pool. Queue/rate limits are global windows:
		// return them immediately rather than rotating into the same wall.
		switch embedErr.Status {
		case http.StatusNotFound, http.StatusBadRequest:
			return providers.EmbeddingResponse{}, embedErr
		case http.StatusTooManyRequests:
			if embedErr.Code == "upstream_busy" {
				return providers.EmbeddingResponse{}, embedErr
			}
			_ = pool.NoteCooldown(account, embedErr.SafeMessage(), embedErr.RetryAfter)
			exclude[uid] = true
		default:
			_ = pool.NoteError(account, embedErr.SafeMessage(), false, false)
			exclude[uid] = true
		}
	}
	if lastErr != nil {
		var embedErr *providers.EmbeddingError
		if errors.As(lastErr, &embedErr) {
			return providers.EmbeddingResponse{}, embedErr
		}
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 502, Type: "server_error", Code: "upstream_error", Message: "embeddings upstream request failed"}
	}
	return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 503, Type: "server_error", Code: "no_account", Message: "no usable WorkBuddy account is available for embeddings"}
}

func (p *Provider) embeddingRequest(ctx context.Context, account *Account, model string, input []string, cfg Config) (providers.EmbeddingResponse, error) {
	if account == nil {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 503, Type: "server_error", Code: "no_account", Message: "no usable WorkBuddy account"}
	}
	auth := account.Auth
	product := strings.TrimSpace(auth.Product)
	if product == "" {
		product = productDesktop
	}
	deviceToken, deviceTokenError := p.chatDeviceToken(auth, product)
	headers := p.chatHeaders(auth, product, model, "", "", deviceToken, deviceTokenError, cfg)
	body, err := json.Marshal(map[string]any{"model": model, "input": input})
	if err != nil {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 400, Type: "invalid_request_error", Code: "invalid_input", Message: "could not encode embeddings input"}
	}
	timeout := 60 * time.Second
	if cfg.TimeoutSeconds > 0 {
		timeout = time.Duration(cfg.TimeoutSeconds * float64(time.Second))
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost,
		strings.TrimRight(p.chatURLFor(product), "/")+embeddingsPath, bytes.NewReader(body))
	if err != nil {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 400, Type: "invalid_request_error", Code: "invalid_request", Message: "embeddings request could not be created"}
	}
	request.Header = headers
	doer := p.chatDoer
	if doer == nil {
		doer = p.transport
	}
	if doer == nil {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 503, Type: "server_error", Code: "transport_unavailable", Message: "WorkBuddy transport is unavailable"}
	}
	response, err := doer.Do(requestCtx, request, account.ProxyURL())
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return providers.EmbeddingResponse{}, ctxErr
		}
		if requestCtx.Err() != nil {
			return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 504, Type: "server_error", Code: "timeout", Message: "WorkBuddy embeddings request timed out"}
		}
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 502, Type: "server_error", Code: "transport_error", Message: "WorkBuddy embeddings transport failed"}
	}
	if response == nil {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 502, Type: "server_error", Code: "upstream_error", Message: "WorkBuddy embeddings returned no response"}
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, embeddingsBodyLimit+1))
	if err != nil {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 502, Type: "server_error", Code: "upstream_error", Message: "could not read embeddings response"}
	}
	if len(raw) > embeddingsBodyLimit {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 502, Type: "server_error", Code: "upstream_error", Message: "embeddings response is too large"}
	}
	var envelope struct {
		Code  int            `json:"code"`
		Msg   string         `json:"msg"`
		Model string         `json:"model"`
		Usage map[string]any `json:"usage"`
	}
	_ = json.Unmarshal(raw, &envelope)
	if envelope.Code == 11351 {
		return providers.EmbeddingResponse{}, &providers.EmbeddingError{Status: 404, Type: "invalid_request_error", Code: "model_not_found", Message: "embedding model not found; only bge-m3 is known to work"}
	}
	if response.StatusCode >= 400 || envelope.Code != 0 {
		return providers.EmbeddingResponse{}, embeddingHTTPError(response.StatusCode, response.Header.Get("Retry-After"), raw, envelope.Code, envelope.Msg)
	}
	return providers.EmbeddingResponse{
		Body: raw, Model: firstNonEmpty(envelope.Model, model), Account: accountUID(account), Usage: envelope.Usage,
	}, nil
}

func embeddingHTTPError(status int, retryAfterHeader string, raw []byte, code int, message string) *providers.EmbeddingError {
	if status < 400 {
		status = http.StatusBadGateway
	}
	typ := "server_error"
	wireCode := "upstream_error"
	switch {
	case code == 11353:
		status, typ, wireCode = http.StatusBadRequest, "invalid_request_error", "input_too_large"
	case code == 6020 || code == 6021:
		status, typ, wireCode = http.StatusTooManyRequests, "rate_limit_error", "upstream_busy"
	case status == http.StatusTooManyRequests:
		typ, wireCode = "rate_limit_error", "rate_limit"
	case status == http.StatusBadRequest:
		typ, wireCode = "invalid_request_error", "invalid_request"
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		status, typ = http.StatusBadGateway, "server_error"
	}
	message = strings.TrimSpace(message)
	if message == "" {
		message = strings.TrimSpace(string(raw))
	}
	if message == "" {
		message = http.StatusText(status)
	}
	retry := parseChatRetryAfter(retryAfterHeader, time.Now())
	if retry <= 0 && (code == 6020 || code == 6021) {
		var envelope struct {
			Data struct {
				RetryAfter float64 `json:"retry_after"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &envelope) == nil && envelope.Data.RetryAfter > 0 {
			retry = time.Duration(envelope.Data.RetryAfter * float64(time.Second))
		}
	}
	out := &providers.EmbeddingError{Status: status, Type: typ, Code: wireCode, Message: truncateText(message, 200), RetryAfter: retry}
	if retry > 0 {
		out.ResetAt = time.Now().Add(retry)
	}
	return out
}
