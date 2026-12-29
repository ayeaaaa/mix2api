package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ayeaaaa/mix2api-v2/internal/core/transport"
	"github.com/ayeaaaa/mix2api-v2/internal/providers"
)

const (
	agenticSearchPath           = "/agenttool/v1/agentic_search"
	agenticSearchMode           = 2
	agenticSearchDefaultTimeout = 120 * time.Second
	agenticSearchMaxTimeout     = 300 * time.Second
	agenticSearchErrorBody      = 64 << 10
)

// OpenAgenticSearch starts one upstream cloud search for the opt-in
// `web_search` backend. It reuses this provider's pool, identity headers,
// transport, token refresh, admission slot, and cooldown state; it never
// creates a second account path or a second billing path.
func (p *Provider) OpenAgenticSearch(ctx context.Context, req providers.AgenticSearchRequest) (providers.AgenticSearchStream, error) {
	if p == nil {
		return providers.AgenticSearchStream{}, errors.New("workbuddy: provider is nil")
	}
	query := strings.TrimSpace(req.Query)
	if len([]rune(query)) < 2 {
		return providers.AgenticSearchStream{}, errors.New("agentic search needs a query of at least 2 characters")
	}
	pool := p.Pool()
	if pool == nil {
		return providers.AgenticSearchStream{}, ErrNoAccount
	}
	doer := p.searchDoer
	if doer == nil {
		doer = p.transport
	}
	if doer == nil {
		return providers.AgenticSearchStream{}, errors.New("workbuddy: search transport is unavailable")
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = agenticSearchDefaultTimeout
	}
	if timeout > agenticSearchMaxTimeout {
		timeout = agenticSearchMaxTimeout
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	if err := requestCtx.Err(); err != nil {
		cancel()
		return providers.AgenticSearchStream{}, err
	}

	exclude := agenticExcludedAccounts(pool, req.AllowedAccounts)
	body, err := json.Marshal(map[string]any{
		"query":       query,
		"search_mode": agenticSearchMode,
		"stream":      true,
		"biz_via":     agenticBizVia(p.realm),
	})
	if err != nil {
		cancel()
		return providers.AgenticSearchStream{}, errors.New("agentic search request could not be encoded")
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := requestCtx.Err(); err != nil {
			cancel()
			return providers.AgenticSearchStream{}, err
		}
		account, pickErr := pool.Pick("", "", exclude)
		if pickErr != nil || account == nil {
			if lastErr == nil {
				lastErr = ErrNoAccount
			}
			break
		}
		uid := strings.TrimSpace(account.UID())
		if uid == "" {
			exclude[""] = true
			continue
		}
		exclude[uid] = true
		if !pool.Acquire(account) {
			continue
		}

		if tokenErr := p.EnsureToken(requestCtx, account); tokenErr != nil {
			pool.Release(account)
			if ctxErr := requestCtx.Err(); ctxErr != nil {
				cancel()
				return providers.AgenticSearchStream{}, ctxErr
			}
			currentUID := strings.TrimSpace(account.UID())
			if currentUID == "" {
				currentUID = uid
			}
			exclude[currentUID] = true
			lastErr = tokenErr
			continue
		}

		account.mu.RLock()
		auth := cloneAuth(account.Auth)
		proxyURL := strings.TrimSpace(account.Auth.ProxyURL)
		account.mu.RUnlock()

		product := normalizeProduct(auth.Product)
		target := agenticSearchTarget(p, auth, product)
		request, requestErr := http.NewRequestWithContext(requestCtx, http.MethodPost, target, bytes.NewReader(body))
		if requestErr != nil {
			pool.Release(account)
			lastErr = errors.New("agentic search request could not be created")
			break
		}
		deviceToken, deviceTokenError := p.chatDeviceToken(auth, product)
		request.Header = p.IdentityHeaders(IdentityOptions{
			UID:              auth.UID,
			Token:            auth.AccessToken,
			Product:          product,
			EnterpriseID:     auth.EnterpriseID,
			TenantID:         auth.EnterpriseID,
			DeviceToken:      deviceToken,
			DeviceTokenError: deviceTokenError,
		})
		// Match chat's desktop/VSCode browser headers. CLI identities do not
		// send X-Requested-With.
		desktopCompat := product == productDesktop && desktopChatCompatEffective(p.Config().DesktopChatCompat)
		if product != productCLI && !desktopCompat {
			origin := oauthOriginForRealm(p.realm)
			language := "en-US"
			if p.realm == realmCN {
				language = "zh-CN"
			}
			request.Header.Set("X-Requested-With", "XMLHttpRequest")
			request.Header.Set("Origin", origin)
			request.Header.Set("Referer", origin+"/")
			request.Header.Set("X-CodeBuddy-Request", "1")
			request.Header.Set("Accept-Language", language)
		}
		request.Header.Set("Accept", "text/event-stream")
		request.Header.Set("Content-Type", "application/json; charset=utf-8")
		request.Header.Set("Accept-Encoding", "identity")

		requestCtxForAccount := transport.WithAccountUID(requestCtx, uid)
		response, doErr := doer.Do(requestCtxForAccount, request, proxyURL)
		if doErr != nil {
			if p.transport != nil {
				p.transport.DropAccountIdle(uid)
			}
			if ctxErr := requestCtx.Err(); ctxErr != nil {
				pool.Release(account)
				cancel()
				return providers.AgenticSearchStream{}, ctxErr
			}
			_ = pool.NoteError(account, "agentic search transport failed", false, false)
			pool.Release(account)
			lastErr = errors.New("agentic search transport failed")
			continue
		}
		if response == nil {
			pool.Release(account)
			_ = pool.NoteError(account, "agentic search returned no response", false, false)
			lastErr = errors.New("agentic search returned no response")
			continue
		}
		if ctxErr := requestCtx.Err(); ctxErr != nil {
			drainAndClose(response.Body)
			pool.Release(account)
			cancel()
			return providers.AgenticSearchStream{}, ctxErr
		}
		status := response.StatusCode
		if status >= 200 && status < 300 && response.Body != nil {
			_ = pool.NoteSearchSuccess(account)
			return providers.AgenticSearchStream{
				Body: &agenticBody{
					ReadCloser: response.Body,
					cancel:     cancel,
					release:    func() { pool.Release(account) },
				},
				Account: uid,
			}, nil
		}
		drainAndClose(response.Body)
		switch {
		case status == http.StatusUnauthorized || status == http.StatusTooManyRequests:
			_ = pool.NoteCooldown(account, fmt.Sprintf("agentic search HTTP %d", status), 10*time.Minute)
			pool.Release(account)
			lastErr = fmt.Errorf("agentic search upstream HTTP %d", status)
			continue
		case status >= 500:
			_ = pool.NoteError(account, fmt.Sprintf("agentic search HTTP %d", status), false, false)
			pool.Release(account)
			lastErr = fmt.Errorf("agentic search upstream HTTP %d", status)
			continue
		default:
			_ = pool.NoteError(account, fmt.Sprintf("agentic search HTTP %d", status), false, false)
			pool.Release(account)
			cancel()
			return providers.AgenticSearchStream{}, fmt.Errorf("agentic search upstream HTTP %d", status)
		}
	}
	cancel()
	if lastErr == nil {
		lastErr = ErrNoAccount
	}
	return providers.AgenticSearchStream{}, lastErr
}

// agenticExcludedAccounts converts an API key allow-list into the pool's
// exclude map. An empty list means every account, matching chat dispatch.
func agenticExcludedAccounts(pool *Pool, allowed []string) map[string]bool {
	exclude := map[string]bool{}
	if pool == nil || len(allowed) == 0 {
		return exclude
	}
	permitted := make(map[string]bool, len(allowed))
	for _, uid := range allowed {
		if value := strings.TrimSpace(uid); value != "" {
			permitted[value] = true
		}
	}
	for _, account := range pool.Accounts() {
		uid := account.UID()
		if uid == "" || !permitted[uid] {
			exclude[uid] = true
		}
	}
	return exclude
}

func agenticSearchTarget(p *Provider, auth Auth, product string) string {
	base := strings.TrimSpace(p.searchBaseURL)
	if base == "" {
		base = strings.TrimSpace(auth.Domain)
	}
	if base == "" {
		base = p.EndpointFor(product)
	}
	if base == "" {
		return ""
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	return strings.TrimRight(base, "/") + agenticSearchPath
}

func agenticBizVia(realm string) string {
	if realmOrDefault(realm) == realmCN {
		return "internal"
	}
	return "public"
}

func drainAndClose(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, agenticSearchErrorBody))
	_ = body.Close()
}

// agenticBody cancels the request context and returns the account admission
// slot once the caller closes the SSE stream. Close is idempotent.
type agenticBody struct {
	io.ReadCloser
	cancel  context.CancelFunc
	release func()
	once    sync.Once
}

func (b *agenticBody) Close() error {
	var err error
	b.once.Do(func() {
		err = b.ReadCloser.Close()
		if b.cancel != nil {
			b.cancel()
		}
		if b.release != nil {
			b.release()
		}
	})
	return err
}
