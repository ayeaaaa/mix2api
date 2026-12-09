# P4 上游 v2.5.0 差异移植 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把上游 v2.3.8–v2.5.0 中仍有价值的能力分阶段移植到 Go v2，默认不改变现有账号、用量、调度和计费行为。

**Architecture:** 每个 P4 子阶段独立分支/PR/版本。Raccoon 媒体复用现有 `providers.MediaProvider` 和 media service；agentic search 复用 `webtools`；身份/协议/额度在现有 provider 和 API 层增量实现；跨出口回退、图片转换、CodeArts 护栏各自独立。

**Tech Stack:** Go 1.26、标准库、现有 `internal/providers/*`、`internal/platform/media`、`internal/platform/webtools`、`internal/platform/usage`、`internal/web/dashboard.html`。

**Spec:** `docs/superpowers/specs/2026-12-09-upstream-parity-p4-design.md`

## Global Constraints

- 只移植行为和接口语义，不复制 Python 代码，不引入 Python 运行时。
- 新能力默认关闭或非限制性；升级不得改变现有账号、用量、调度、计费。
- 每个子阶段独立 PR，基于最新 `main`；不堆叠跨阶段依赖。
- 复用现有 API Key、账号白名单、并发、用量、脱敏边界；不新建计费。
- 官方 release 镜像部署；保留账号/用量/回滚容器/compose 备份。
- `make check` 必须全绿；dashboard 改动同步 `assets.go` hash/size 与 `tests/oracle/dashboard.md`。
- 不重新开启已关闭的 embeddings PR；不新增浏览器代理字段。

## Review Focus

1. Raccoon media 关闭时 `/v1/images/*` 必须保持当前行为（404/403），不能因为新增 hook 意外接单。
2. Raccoon 凭证导入/续期失败不能泄漏 access/refresh token 或 IAM 会话。
3. 跨出口回退只在目标出口目录真实存在该模型时发生；不能把 `-1017` 等后缀原样发给别的出口。
4. 图片格式转换失败必须 415，不能静默把原格式透传给上游。
5. CodeArts 5xx/上下文/图片预算错误不能给健康账号打冷却。

---

### Task 1: Raccoon media provider 与模型目录

**Files:**
- Modify: `internal/providers/raccoon/capabilities.go`
- Create: `internal/providers/raccoon/media.go`
- Modify: `internal/providers/raccoon/provider.go`
- Test: `internal/providers/raccoon/capabilities_test.go`
- Test: `internal/providers/raccoon/media_test.go`

**Interfaces:**
- Consumes: `providers.MediaProvider`, `providers.MediaRequest`, `providers.MediaImageResult`, `providers.MediaError`.
- Produces: `func (p *Provider) Capabilities() providers.Capabilities` with `MediaGeneration/MediaImages` only when `raccoon.media_enabled` is true.
- Produces: `func (p *Provider) MediaModels(ctx context.Context, realm string) ([]providers.Model, error)` returning Raccoon image models with `tags`/`modalities`.
- Produces: `func (p *Provider) GenerateImage(ctx, req) (providers.MediaImageResult, error)` and `EditImage(...)`.
- Produces: all other `providers.MediaProvider` methods; video methods return `no_media_model` until implemented.

- [ ] **Step 1: Write failing tests**

`media_test.go`:
```go
func TestRaccoonMediaDisabledByDefault(t *testing.T) {
    p := newTestProvider(t)
    if p.Capabilities().MediaGeneration || p.Capabilities().MediaImages { t.Fatal("media enabled by default") }
}
func TestRaccoonMediaModelsExposeImageTag(t *testing.T) {
    p := newTestProviderWithMedia(t)
    models, err := p.MediaModels(context.Background(), "raccoon")
    // assert at least one model with tag image_generation
}
```
`capabilities_test.go` update expected media flags.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/providers/raccoon -run 'TestRaccoonMedia' -v`
Expected: FAIL because `MediaModels`/capabilities are absent.

- [ ] **Step 3: Implement minimal media surface**

Add `media_enabled` to Raccoon config/view (default false). Implement `Capabilities`, `MediaModels`, and stubs returning `providers.MediaError{Code:"no_media_model"}` until Task 2. Reuse existing Raccoon catalog discovery.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/providers/raccoon -run 'TestRaccoonMedia' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/raccoon
git commit -m "feat(raccoon): expose opt-in media capability"
```

### Task 2: Raccoon 生图/改图与 multipart

**Files:**
- Modify: `internal/providers/raccoon/media.go`
- Modify: `internal/providers/raccoon/routes.go`
- Modify: `internal/api/media.go`
- Test: `internal/providers/raccoon/media_test.go`
- Test: `internal/api/media_test.go`

**Interfaces:**
- Consumes: Raccoon upstream image endpoints discovered from `/model_catalog`; existing media service `GenerateImage/EditImage`.
- Produces: JSON and `multipart/form-data` support; image size clamped to `3840` / `3840x2160`.
- Produces: `providers.MediaImageResult{URL,B64JSON,Credit,Account,Kind}`.

- [ ] **Step 1: Write failing tests**

Cover:
- JSON `prompt` returns URL and credit.
- multipart image edit passes bytes to Raccoon.
- `size=9999x9999` clamps to `3840x2160`.
- upstream 4xx maps to `MediaError{Code:"invalid_request"}`; 402 → `no_credit`; 429 → `rate_limit`.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/providers/raccoon -run 'TestRaccoonImage' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Use Raccoon account selection/refresh helpers. Parse JSON/multipart; clamp dimensions; call upstream; decode `data[0].url`/`b64_json` and `usage.credit`. Map errors with stable `MediaError` codes.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/providers/raccoon ./internal/api -run 'TestRaccoonImage|TestMediaRaccoon' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/raccoon internal/api
git commit -m "feat(raccoon): image generation and edits"
```

### Task 3: Raccoon 认证加固

**Files:**
- Modify: `internal/providers/raccoon/oauth.go`
- Modify: `internal/providers/raccoon/token.go`
- Modify: `internal/providers/raccoon/routes.go`
- Test: `internal/providers/raccoon/oauth_test.go`
- Test: `internal/providers/raccoon/token_test.go`

**Interfaces:**
- Produces: paste credential import accepting full JSON, callback URL, `ac_...`, bare JWT, `refresh_token`.
- Produces: `session_capped` terminal state after 30-day IAM cap; `/iam/confirm`; `/devices_current_bind` with `100002` recognized.
- Produces: single-flight refresh; no secret in errors/views.

- [ ] **Step 1: Write failing tests**

Cover:
- paste each credential shape → account saved/enabled.
- refresh 401/session cap → `needRelogin`/`session_capped`, no token leak.
- device bind 100002 → treated as already bound, not error.
- concurrent refresh only one upstream call.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/providers/raccoon -run 'TestRaccoon(Auth|Paste|Session|Device)' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add paste parser and routes; reuse existing redaction; add session-cap flag to account view; implement IAM confirm/device bind; ensure single-flight.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/providers/raccoon -run 'TestRaccoon(Auth|Paste|Session|Device)' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/raccoon
git commit -m "feat(raccoon): harden credential import and refresh"
```

### Task 4: Raccoon 看板与设置

**Files:**
- Modify: `internal/web/dashboard.html`
- Modify: `internal/web/assets.go`
- Modify: `tests/oracle/dashboard.md`
- Test: `tests/dashboard` existing route/JS contract

**Interfaces:**
- Consumes: Raccoon settings view (`media_enabled`, session state) and existing account views.
- Produces: Raccoon media toggle, paste/import UI, session-cap badge, credit detail.

- [ ] **Step 1: Write failing dashboard assertions**

Add a JS test that the Raccoon settings section contains the media toggle and paste import control; route contract includes any new fetch paths.

- [ ] **Step 2: Run failing test**

Run: `go test ./tests/dashboard -run 'Raccoon' -v`
Expected: FAIL.

- [ ] **Step 3: Implement UI + translations**

Add compact controls in the existing Raccoon section; wire `saveRaccoonSettings`; show `session_capped` badge; update hash/size.

- [ ] **Step 4: Run tests**

Run: `go test ./tests/dashboard -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/web/dashboard.html internal/web/assets.go tests/oracle/dashboard.md tests/dashboard
git commit -m "feat(dashboard): Raccoon media and auth controls"
```

### Task 5: Agentic Search 后端

**Files:**
- Create: `internal/platform/webtools/agentic.go`
- Modify: `internal/platform/webtools/service.go`
- Modify: `internal/platform/settings/service.go`
- Modify: `internal/app/platform.go`
- Test: `internal/platform/webtools/agentic_test.go`
- Test: `internal/platform/settings/settings_test.go`

**Interfaces:**
- Produces: `type AgenticProvider struct { ... }` implementing existing search provider interface.
- Consumes: `/agenttool/v1/agentic_search` SSE, realm/key account allow-list, timeout 120s/300s.
- Produces: settings `web_search_backend` enum `local|agentic`, default `local`.

- [ ] **Step 1: Write failing tests**

Cover SSE frames → citations/sources; `<selected-refs>` cleaning; 429/5xx → error not panic; disabled backend falls back to local; timeout bounds.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/platform/webtools -run 'TestAgentic' -v`
Expected: FAIL.

- [ ] **Step 3: Implement provider + settings wiring**

Parse SSE, extract summary/sources, return existing `web_search` result shape; only enabled when setting is `agentic`; preserve local fallback.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/platform/webtools ./internal/platform/settings -run 'TestAgentic|TestWebSearchBackend' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/platform/webtools internal/platform/settings internal/app
git commit -m "feat(webtools): opt-in agentic search backend"
```

### Task 6: 身份版本与 X-Client 头

**Files:**
- Modify: `internal/providers/workbuddy/identity.go`
- Modify: `internal/providers/workbuddy/chat.go`
- Modify: `internal/providers/workbuddy/catalog.go`
- Modify: `internal/providers/workbuddy/credits.go`
- Test: `internal/providers/workbuddy/identity_test.go`
- Test: `internal/providers/workbuddy/chat_test.go`

**Interfaces:**
- Produces: defaults `DesktopIntl=5.11.7`, `DesktopCLI=2.176.0`.
- Produces: `desktopClientHeaders(realm) http.Header` with `X-Client-Version`, `X-Client-Platform`, `X-Client-Product` (`WorkBuddy` CN / `workbuddy-ai` intl).
- Consumes: existing `Versions` overrides; client-visible model/usage unchanged.

- [ ] **Step 1: Write failing tests**

Assert new defaults; chat/catalog/billing headers include three X-Client headers; CN/intl product values; stored override still wins.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/providers/workbuddy -run 'TestIdentity|TestClientHeaders' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Bump defaults and add header helper; merge into chat, catalog, credits paths; keep existing UA/version overrides.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/providers/workbuddy -run 'TestIdentity|TestClientHeaders' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/workbuddy
git commit -m "feat(workbuddy): update desktop identity and client headers"
```

### Task 7: 协议兼容（pool_busy / usage 帧 / 品牌清洗）

**Files:**
- Modify: `internal/providers/workbuddy/chat.go`
- Modify: `internal/providers/workbuddy/stream.go`
- Modify: `internal/providers/workbuddy/sanitize.go`
- Test: `internal/providers/workbuddy/chat_test.go`
- Test: `internal/providers/workbuddy/stream_test.go`
- Test: `internal/providers/workbuddy/sanitize_test.go`

**Interfaces:**
- Produces: pool/admission busy → HTTP 429 `pool_busy` + `Retry-After: 5`.
- Produces: usage frame with empty delta choices; drop empty-choices usage shells.
- Produces: brand reduction only in system/developer; user/assistant/tool unchanged.

- [ ] **Step 1: Write failing tests**

Cover busy error status/body/header; strict usage frame shape; brand words in assistant/tool preserved while system sanitized.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/providers/workbuddy -run 'TestPoolBusy|TestUsageFrame|TestBrandScope' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Map admission errors to 429; adjust usage chunk normalizer; add `brand` scope parameter to sanitizer callers.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/providers/workbuddy -run 'TestPoolBusy|TestUsageFrame|TestBrandScope' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/workbuddy
git commit -m "fix(workbuddy): pool busy and stream protocol compatibility"
```

### Task 8: 单账号 reserveCreditsOverride

**Files:**
- Modify: `internal/providers/workbuddy/auth.go`
- Modify: `internal/providers/workbuddy/account.go`
- Modify: `internal/providers/workbuddy/credits.go`
- Modify: `internal/providers/workbuddy/routes.go`
- Modify: `internal/platform/settings/service.go`
- Modify: `internal/web/dashboard.html`
- Test: `internal/providers/workbuddy/credits_test.go`
- Test: `internal/providers/workbuddy/routes_test.go`

**Interfaces:**
- Produces: `Auth.ReserveCreditsOverride *int` (`nil` inherit, `0` no reserve, `>0` override).
- Produces: `Account.ReserveCredits` effective value; `applyReserveCredits` prefers override.
- Produces: `/accounts/set` accepts `reserveCreditsOverride`; panel input persists/reloads.

- [ ] **Step 1: Write failing tests**

Cover nil/0/positive; save/reload/import; free-model exemption; invalid negative rejected.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/providers/workbuddy -run 'TestReserveOverride' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add pointer field with JSON `reserveCreditsOverride`, effective calculation, route validation, UI column.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/providers/workbuddy -run 'TestReserveOverride' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/workbuddy internal/platform/settings internal/web
git commit -m "feat(workbuddy): per-account reserve credits override"
```

### Task 9: MCP 只读预检工具

**Files:**
- Modify: `internal/api/mcp.go`
- Test: `internal/api/mcp_test.go`

**Interfaces:**
- Produces: MCP tools `get_credit_balance` and `get_model_remaining`.
- Consumes: existing credit snapshot and 24h remaining estimate; zero upstream requests.
- Produces: same API-key realm binding, account allow-list, and account-name redaction as existing tools.

- [ ] **Step 1: Write failing tests**

Cover tool list includes both tools; `get_credit_balance` returns local snapshot/null; `get_model_remaining` filters by realm/model substring; no usage row and no upstream call; account names redacted.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/api -run 'TestMCPPreflight' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add tool schemas and call branches; reuse existing read-only services; return text JSON; never charge.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/api -run 'TestMCPPreflight' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/api/mcp.go internal/api/mcp_test.go
git commit -m "feat(mcp): read-only credit and remaining tools"
```

### Task 10: 统计别名、CodeArts 估价与用量出口

**Files:**
- Modify: `internal/platform/usage/*.go`
- Modify: `internal/platform/settings/service.go`
- Modify: `internal/platform/pricing/*.go`
- Modify: `internal/api/usage.go`
- Modify: `internal/web/dashboard.html`
- Test: `internal/platform/usage/*_test.go`
- Test: `internal/platform/pricing/*_test.go`
- Test: `internal/api/usage_test.go`

**Interfaces:**
- Produces: `stats_model_aliases` map; aggregation uses alias, recent rows keep original.
- Produces: `codearts_pricing_estimate` default false.
- Produces: `/usage/board?realm=...` and dashboard realm filter.

- [ ] **Step 1: Write failing tests**

Cover alias aggregation; CodeArts suffix estimate on/off; board realm filter/cache key; invalid realm ignored.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/platform/usage ./internal/platform/pricing ./internal/api -run 'TestStatsAlias|TestCodeArtsPricing|TestUsageBoardRealm' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add settings/view; alias fold; estimate switch; realm query and UI.

- [ ] **Step 4: Run tests**

Run: same command
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/platform internal/api internal/web
git commit -m "feat: stats aliases, CodeArts estimate and usage realm"
```

### Task 11: 跨出口回退链与模型翻译

**Files:**
- Modify: `internal/providers/workbuddy/config.go`
- Modify: `internal/providers/workbuddy/chat.go`
- Create: `internal/providers/workbuddy/exit_fallback.go`
- Modify: `internal/platform/settings/service.go`
- Modify: `internal/web/dashboard.html`
- Test: `internal/providers/workbuddy/chat_test.go`
- Test: `internal/providers/workbuddy/exit_fallback_test.go`

**Interfaces:**
- Produces: `realm_fallback_chain` ordered list, default off.
- Produces: `resolveExitModel(fromRealm, toRealm, model) (string,bool)` using explicit mapping then target catalog.
- Consumes: API key `AllowedAccounts`; no cross-realm fallback when explicitly bound.

- [ ] **Step 1: Write failing tests**

Cover chain order/dedupe; `-1017` translation; missing target model no fallback; explicit realm no fallback; allowed accounts preserved.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/providers/workbuddy -run 'TestExitFallback|TestExitModelTranslation' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add config/view/settings; resolve model before opening peer; preserve requested model in usage.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/providers/workbuddy -run 'TestExitFallback|TestExitModelTranslation' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/workbuddy internal/platform/settings internal/web
git commit -m "feat(workbuddy): cross-exit fallback chain and model translation"
```

### Task 12: 图片格式兼容转换

**Files:**
- Create: `internal/platform/media/imageformat.go`
- Modify: `internal/platform/media/service.go`
- Modify: `internal/api/media.go`
- Modify: `internal/platform/settings/service.go`
- Test: `internal/platform/media/imageformat_test.go`
- Test: `internal/api/media_test.go`

**Interfaces:**
- Produces: `NormalizeImage(data []byte, policy string) ([]byte, string, error)`.
- Supports TIFF/SVG/AVIF/HEIC/HEIF/BMP/JP2/ICO/TGA → PNG/JPEG; 32MB/40MP/timeout limits.
- Produces: `image_format_policy` default `auto`; conversion failure → 415.

- [ ] **Step 1: Write failing tests**

Cover magic/MIME detection, BMP pure-Go conversion, unsupported → 415, oversize → 413/415, passthrough PNG/JPEG.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/platform/media ./internal/api -run 'TestImageFormat' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Detect format by magic; use pure-Go BMP; external converters when available; enforce limits; wire into image edit/generate and CodeArts/Raccoon media paths.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/platform/media ./internal/api -run 'TestImageFormat' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/platform/media internal/api internal/platform/settings
git commit -m "feat(media): image format compatibility conversion"
```

### Task 13: CodeArts 5xx/上下文/图片预算/流拒绝

**Files:**
- Modify: `internal/providers/codearts/chat.go`
- Modify: `internal/providers/codearts/stream.go`
- Modify: `internal/providers/codearts/models.go`
- Modify: `internal/providers/codearts/oauth.go`
- Test: `internal/providers/codearts/chat_test.go`
- Test: `internal/providers/codearts/stream_test.go`
- Test: `internal/providers/codearts/oauth_test.go`

**Interfaces:**
- Produces: upstream 5xx passthrough + one backoff retry, no cooldown.
- Produces: context fit with cold-start fallback; 9.5 MiB base64 image budget → 400.
- Produces: in-stream `param is invalid` → 429 `UPSTREAM_STREAM_REJECTED`; first frame remains 400.
- Produces: random 72-hex OAuth state pending PKCE exchange.

- [ ] **Step 1: Write failing tests**

Cover 5xx status/body/retry count; context shrink; image budget; in-stream rejection status; random state callback exchange.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/providers/codearts -run 'TestCodeArts(5xx|Context|ImageBudget|StreamRejected|OAuthState)' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add error type/retry; fit context; image budget; stream rejection mapping; pending OAuth exchange.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/providers/codearts -run 'TestCodeArts(5xx|Context|ImageBudget|StreamRejected|OAuthState)' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/codearts
git commit -m "fix(codearts): 5xx retry, context and image guards"
```

### Task 14: 远程目录开关与 settings 损坏防护

**Files:**
- Modify: `internal/providers/workbuddy/catalog.go`
- Modify: `internal/providers/workbuddy/config.go`
- Modify: `internal/core/config/store.go`
- Modify: `internal/platform/settings/service.go`
- Modify: `internal/api/settings.go`
- Test: `internal/providers/workbuddy/catalog_test.go`
- Test: `internal/core/config/store_test.go`
- Test: `internal/platform/settings/settings_test.go`

**Interfaces:**
- Produces: `catalog_remote_enabled` setting default true; false replays the archived catalog and preserves live model IDs for the intl alias.
- Produces: `settings_load_error` state; BOM/parse failure never overwrites the original file and never falls back to `admin`.
- Produces: remote catalog completion/filter keeps generation models out of chat lists while retaining media tags.

- [ ] **Step 1: Write failing tests**

Cover remote-off replay + live ID hydration; BOM/truncated settings reject write; generation model filtered from chat; archive source preserved.

- [ ] **Step 2: Run failing tests**

Run: `go test ./internal/providers/workbuddy ./internal/core/config ./internal/platform/settings -run 'TestCatalogRemote|TestSettingsCorrupt' -v`
Expected: FAIL.

- [ ] **Step 3: Implement**

Add setting/view; archive replay path; settings corrupt guard and BOM read; catalog filter.

- [ ] **Step 4: Run tests**

Run: same command
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/providers/workbuddy internal/core/config internal/platform/settings internal/api
git commit -m "fix: catalog remote switch and settings corruption guard"
```

## Self-Review

- Spec coverage: P4a → Tasks 1–4; P4b → Task 5; P4c → Tasks 6–8; P4d → Tasks 9–10; P4e → Tasks 11–12; P4f → Tasks 13–14.
- 每个任务有独立文件、接口、测试和提交点。
- 默认关闭/非限制性约束已写入每个任务的验收。
- 未覆盖项：Python 特有的 `__main__`/logstore/TLS 桥/OpenWrt 打包，设计文档已列为非目标。
- 依赖顺序：Task 1→2→3→4 可顺序；Task 6/7/8 互相独立；Task 11 依赖 Task 6 的 catalog/identity 基础；Task 12 依赖 media service；Task 13/14 独立。
