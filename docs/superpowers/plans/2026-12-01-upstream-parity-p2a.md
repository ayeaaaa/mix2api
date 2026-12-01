# P2a 11-128 内容抢救 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** WorkBuddy 上游返回 `11-128 / unapproved channel`（400/403）时，按三阶段改写 system/tools 并在同一账号内重试，成功后按指纹缓存命中阶段；不消耗换号预算、不冷却账号。

**Architecture:** 新增 `rescue.go`（纯函数 + 指纹缓存），在 `openChat` 的单账号失败分支、释放槽位之前插入救援调用；救援重试走既有 `sendChatWithAuthRetry`，成功/失败都不进入账号错误记账。`prompt.mode == custom` 时跳过。

**Tech Stack:** Go 1.26 标准库；WorkBuddy provider 既有 `chatTestFake`/`newChatTestServer` 夹具。

**Spec:** `docs/superpowers/specs/2026-12-01-upstream-parity-design.md`（P2 第 6 项）

## Global Constraints

- 只改 `internal/providers/workbuddy`（rescue.go、chat.go 及其测试）。
- 三阶段顺序固定：`split_system` → `strip_system` → `neutral_minimal`。
- 救援预算独立：不增加 `attemptLimit`、不写 `exclude`、不调用 `pool.NoteError`/`NoteCooldown`。
- 缓存 key = `(realm, model, promptMode, system 文本, tools JSON)` 的 SHA-256；TTL 30 分钟、最多 1024 条；仅在确认成功后写入；命中阶段再次失败时立即失效并回退原文重试一次。
- `prompt.mode` 从 `settings` 读取；`custom` 不救援，读不到/非法值按 `passthrough` 处理。
- 救援只对 11-128 / unapproved channel 触发；其他 400/403 保持原行为。
- 阶段 3 的工具描述截断上限 120 字符；中性 system 提示词固定为 `You are a helpful AI assistant.`。
- `make check` 必须全绿。

## Review Focus

1. 400 与 403 包装的 11-128 都能触发救援，其他 400/403 不触发 → Task 2 测试。
2. custom prompt 模式完全不救援 → Task 2 测试。
3. 三阶段依次尝试；全部失败返回原始错误且账号无错误记账 → Task 2 测试。
4. 成功阶段被缓存，下一次同指纹请求直接命中；命中后再次被拦时缓存失效并回退原文 → Task 3 测试。
5. 救援成功不消耗换号次数（同请求后续仍可正常 failover）→ Task 2 测试。
6. 阶段变换不修改用户/assistant/tool 消息正文（除 stage 1 的 [Context] 前缀与 stage 3 的清理）→ Task 1 测试。

---

### Task 1: 救援阶段变换与指纹

**Files:**
- Create: `internal/providers/workbuddy/rescue.go`
- Test: `internal/providers/workbuddy/rescue_test.go`

**Interfaces:**
- Produces: `rescueStage` 常量（`rescueStageSplit=1`、`rescueStageStrip=2`、`rescueStageNeutral=3`）。
- Produces: `rescueKey(realm, model, promptMode string, messages []any, tools any) string`。
- Produces: `rescueApply(body map[string]any, stage int) map[string]any` — 返回深拷贝，绝不修改入参。
- Produces: `rescueCacheGet(key string) (int, bool)` / `rescueCachePut(key string, stage int)` / `rescueCacheDelete(key string)` / `resetRescueCache()`（测试用）。

- [ ] **Step 1: 写失败测试**

`rescue_test.go` 覆盖 Review Focus 6：stage 1 把 system/developer 文本折叠进首条 user 的 `[Context]` 前缀并替换为中性 system；stage 2 移除全部 system/developer 并只留中性 system；stage 3 在 stage 2 基础上把 `tools[].function.description` 截到 120 字符；用户正文与工具参数不被改写；`rescueApply` 不修改入参；`rescueKey` 对相同输入稳定、对 system/tools 变化敏感。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/providers/workbuddy -run TestRescue -count=1 -v`
Expected: FAIL（`rescueApply` 等未定义）

- [ ] **Step 3: 实现**

按 Interfaces 实现；内容提取支持 string 与 `[]any` parts（`{"type":"text","text":...}`）；tools 支持 `tools[].function.description` 与 `tools[].description` 两种形状；缓存用 `sync.Mutex` + `map[string]rescueCacheEntry`，惰性清理过期条目。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./internal/providers/workbuddy -run TestRescue -count=1`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/providers/workbuddy/rescue.go internal/providers/workbuddy/rescue_test.go
git commit -m "feat(workbuddy): add 11-128 rescue transforms"
```

### Task 2: 接入 openChat 救援循环

**Files:**
- Modify: `internal/providers/workbuddy/chat.go`
- Test: `internal/providers/workbuddy/chat_test.go`

**Interfaces:**
- Consumes: Task 1 的 `rescueKey`/`rescueApply`/`rescueStage*`/缓存方法。
- Produces: `(p *Provider) tryRescue(ctx, account, baseBody, model, req, cfg, turnRequestID, vscodeConversationID, refreshed, promptMode) (*chatStream, bool)` — 成功返回流和 true；所有阶段失败返回 nil/false；不做账号记账。
- Produces: `rescueableError(err error) bool` — 仅 `KindInvalid`/`KindContentRejected` 且消息含 `11-128` 或 `unapproved channel`。
- Produces: `(p *Provider) promptMode() string` — 读 `settings["prompt"]["mode"]`，仅接受 custom/append，其余 passthrough。

- [ ] **Step 1: 写失败测试**

在 `chat_test.go` 增加：
- `TestChatRescueSucceedsOn11128`：fake 对首次请求返回 400 `{"code":"11-128","msg":"unapproved channel"}`，对带 `[Context]` 的请求返回成功；断言 OpenChat 成功、fake 2 次、账号无 CoolUntil/ErrCount/Disabled、stream 正常。
- `TestChatRescue403UnapprovedChannel`：同样的消息用 403 包装，仍成功。
- `TestChatRescueSkipsCustomPrompt`：settings `prompt.mode=custom`，fake 只返回 11-128；断言 OpenChat 返回 400 错误且 fake 仅 1 次。
- `TestChatRescueNonRescue400Untouched`：普通 400 不重试（fake 1 次）。
- `TestChatRescueDoesNotConsumeFailoverBudget`：账号 a 返回 11-128 且救援全失败，账号 b 成功；断言最终成功、b 被调用（救援不阻断后续换号）。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/providers/workbuddy -run 'TestChatRescue' -count=1 -v`
Expected: FAIL（救援未实现，首次 11-128 直接返回）

- [ ] **Step 3: 实现**

在 `openChat` 的 `attemptErr` 分支、`pool.Release(account)` 之前：

```go
if rescueableError(attemptErr) {
    if stream, ok := p.tryRescue(...); ok {
        // 复用成功路径：NoteSuccess / affinity / BindSession / return
    }
}
```

`tryRescue`：按缓存阶段或 1..3 依次 `rescueApply` + `sendChatWithAuthRetry`；成功写缓存并返回；若命中缓存阶段失败则 `rescueCacheDelete` 并用原文重试一次；原文也失败返回 false。所有失败不记账。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./internal/providers/workbuddy -count=1`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/providers/workbuddy/chat.go internal/providers/workbuddy/chat_test.go
git commit -m "feat(workbuddy): retry 11-128 requests with rescue stages"
```

### Task 3: 缓存命中/失效与收尾

**Files:**
- Modify: `internal/providers/workbuddy/chat.go`（如需）
- Test: `internal/providers/workbuddy/chat_test.go`
- Modify: `CHANGELOG.md`

- [ ] **Step 1: 写缓存测试**

- `TestChatRescueCacheHitSkipsStage1`：第一次成功缓存 stage 1；第二次 fake 直接接受 `[Context]` 请求；断言第二次只发 1 次且带前缀。
- `TestChatRescueCacheInvalidation`：先缓存 stage 1；随后 fake 拒绝带前缀请求但接受原文；断言缓存被删除、原文重试一次并成功。
- `resetRescueCache()` 在每个测试开头调用（t.Cleanup）。

- [ ] **Step 2: 运行确认失败/通过**

Run: `go test ./internal/providers/workbuddy -run 'TestChatRescueCache' -count=1 -v`
Expected: 先 FAIL（缓存行为未接好）→ 实现后 PASS。

- [ ] **Step 3: CHANGELOG + 全量验证**

Run: `make check`
Expected: 全绿

- [ ] **Step 4: 提交**

```bash
git add CHANGELOG.md internal/providers/workbuddy/chat.go internal/providers/workbuddy/chat_test.go
git commit -m "docs: record p2a rescue changes"
```
