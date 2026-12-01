# P1 CodeArts 稳定性（连接层错误、账号×模型、可配置冷却）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** CodeArts 连接层错误不再冷却账号、模型权限错误只标记 (账号×模型) 而不连坐整号、冷却参数可配置。

**Architecture:** 在 `Pool` 增加 `NoteEgress`（只记 last_error）与账号级 (model → reason, until) 不可用表；`OpenChat` 失败分支的判定顺序改为 模型不可用 → egress → 原有 Kind 分支；冷却时长从包常量改为 `Config` 字段，经既有 `SetConfig`/`SaveConfigForStation` 链路生效。

**Tech Stack:** Go 1.26 标准库；测试复用 `internal/providers/codearts` 的 `t5Fake`/`newT5Provider` 夹具；面板为 `internal/web/dashboard.html` 单文件。

**Spec:** `docs/superpowers/specs/2026-12-01-upstream-parity-design.md`（P1 部分与 §8 决定 3/4/5）

## Global Constraints

- 只改 `internal/providers/codearts`、其测试、`internal/web/dashboard.html` 与 `CHANGELOG.md`；不动其他 provider。
- 判定顺序（`OpenChat` 失败分支）：先 `codeArtsModelUnavailableReason`，再 `apiErr.Egress`，最后原 Kind 分支——502/503/504 包裹的模型权限错误是业务错误，不能落入 egress 分支。
- egress 判定沿用现有 `APIError.Egress`（传输错误 + 502/503/504），不新增标记。
- 账号×模型不可用：内存态（重启清零），TTL 常量 `30 * time.Minute`，不写入 state.json、不写入账号级 `last_error`（避免通知误报）。
- 新配置默认值：`soft_cooldown_seconds=60`、`err_cooldown_seconds=600`、`err_threshold=3`（与现行为一致）；`credit_cooldown_seconds=0`、`auth_cooldown_seconds=0`（0=关闭，保持现行的积分停泊/认证终止路径）、`auth_cooldown_max_seconds=1800`。
- 未配置新字段时所有现有行为不变（除设计明确改变的 egress 三振）。
- `make check` 必须全绿（含 dashboard JS 测试）。

## Review Focus

1. 传输错误/503 瞬断只换号：不设 CoolUntil、不加 err_count、last_error 有记录、账号可继续被选中 → Task 1 测试。
2. 非 egress 的上游 500 仍走三振（err_count 递增）→ Task 1 测试（现有 503 用例期望值需按新行为更新，500 用例不动）。
3. 模型权限错误（TM.000010051，无论包在 403 还是 502 里）不再禁用/冷却账号；同账号其他模型照常服务 → Task 2 测试。
4. 全部目录内账号都被标记该模型不可用 → 返回可读原因、不再无限重试；目录缺失该模型的账号仍保留候选回退 → Task 2 测试。
5. 成功调用曾标记的模型后结论清除 → Task 2 测试。
6. 新冷却配置全为默认（credit/auth=0）时，积分耗尽仍走停泊、401/403 仍走终止；显式配置后才走可恢复冷却 → Task 3 测试。

---

### Task 1: egress 错误不冷却账号

**Files:**
- Modify: `internal/providers/codearts/pool.go`（新增 `NoteEgress`）
- Modify: `internal/providers/codearts/chat.go`（失败分支插入 egress 判定）
- Test: `internal/providers/codearts/chat_test.go`

**Interfaces:**
- Produces: `(p *Pool) NoteEgress(a *Account, message string) error` — 只写脱敏 `LastError`（200 runes 截断），不改 `ErrCount`/`CoolUntil`/`Disabled`，经 `mutateState` 持久化。
- Produces: 失败分支新入口：`if apiErr.Egress { NoteEgress; Release; exclude; lastErr; continue }`，位于 Kind 分支之前、模型不可用判定之后（Task 2 会插到它前面）。

- [ ] **Step 1: 写失败测试**

在 `chat_test.go` 的 `TestChatSoftFailuresFailOver` 之后新增 `TestChatEgressErrorsDoNotCool`：u1 请求返回 503（Egress），u2 成功；断言 `u1.CoolUntil == 0`、`u1.ErrCount == 0`、`u1.LastError != ""`、`u1.Disabled == false`、fake 调用 2 次、无 slot 泄漏。另加传输错误用例：`provider.transport` 不可注入时用 502/503/504 HTTP 模拟即可（Egress 标记来源相同）。

同时把现有 `TestChatSoftFailuresFailOver` 的 `503` 用例改为 `wantErrCount: 0`（并在用例注释里注明 503 是 egress 类），`500` 用例保持 `wantErrCount: 1`。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/providers/codearts -run 'TestChatEgressErrorsDoNotCool|TestChatSoftFailuresFailOver' -count=1 -v`
Expected: FAIL（503 用例 err_count=1≠0；新用例 CoolUntil/ErrCount 非零）

- [ ] **Step 3: 实现**

`pool.go` 新增 `NoteEgress`（仿 `NoteSuccess` 的 changed 判定：仅当 `LastError` 变化时写盘）。`chat.go` 失败循环里、`switch apiErr.Kind` 之前插入 egress 分支（保持 `lastErr = attemptErr` 与 `transport.NoteEgressTransient` 既有调用不变）。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./internal/providers/codearts -run 'TestChatEgress|TestChatSoftFailures|TestChatAuthFailures|TestChat' -count=1`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/providers/codearts/pool.go internal/providers/codearts/chat.go internal/providers/codearts/chat_test.go
git commit -m "feat(codearts): egress errors rotate without cooling accounts"
```

### Task 2: 账号 × 模型不可用

**Files:**
- Modify: `internal/providers/codearts/account.go`（不可用表 + 方法 + `accountSelection`/`View` 投影）
- Modify: `internal/providers/codearts/chat.go`（原因识别、失败分支、成功清除、`noAccountError`）
- Modify: `internal/providers/codearts/pool.go`（`Pick` 过滤）
- Modify: `internal/web/dashboard.html`（账号表状态列「模型受限」徽章 + 两个翻译词典）
- Test: `internal/providers/codearts/model_unusable_test.go`（新建）

**Interfaces:**
- Produces: `type modelUnavailability struct { reason string; until time.Time }`；Account 新增 `modelUnusable map[string]modelUnavailability`（`a.mu` 保护，内存态）。
- Produces: `(a *Account) MarkModelUnusable(model, reason string, ttl, now)` / `MarkModelUsable(model)` / `ModelUnusable(model, now) (string, bool)` / `modelUnusableSnapshot(now) []map[string]any`。
- Produces: `codeArtsModelUnavailableReason(err error) string` — 识别 `TM.000010051`/`无权调用该模型`、`inferhub.002002009`/`not registered`、`4004.200`/`benefit not found`。
- Produces: `accountSelection` 新增 `modelUnusable bool`；`AccountView` 新增 `ModelUnusable []map[string]any`（json `model_unusable`，含 model/reason/until）。
- Consumes: `modelUnusableTTL = 30 * time.Minute` 常量；Task 1 的失败分支（本任务插到 egress 分支之前）。

- [ ] **Step 1: 写失败测试**

新建 `model_unusable_test.go`，覆盖 Review Focus 3/4/5：
- 单账号 + TM.000010051（HTTP 403 与 502 两种包裹）：请求失败返回可读错误；断言账号 `Disabled=false`、`CoolUntil=0`、`ErrCount=0`（不被连坐）；`ModelUnusable("glm-5.2")` 返回原因；随后用账号目录里的另一模型请求成功（不被标记影响）。
- 两账号都被标记 → 第三次请求直接返回包含「无此模型权限」的错误，且不再发起上游调用（fake 调用数不增加）。
- 目录缺失模型（账号 `Models` 不含该 id）+ 无任何标记 → 仍走候选回退（现有行为保留）。
- 成功调用后 `ModelUnusable` 返回 false（先标记、再成功、再断言清除）。
- Pick 过滤：标记后 `Pick` 不再返回该账号给该模型，但 affinity 快路径同样跳过。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/providers/codearts -run TestModelUnusable -count=1 -v`
Expected: FAIL（方法未定义/行为为旧连坐路径）

- [ ] **Step 3: 实现**

`account.go`：表 + 四方法 + `selectionSnapshot` 填充 `modelUnusable`（TTL 过期视为可用并顺手清理）+ `viewAt` 投影快照。`chat.go`：`codeArtsModelUnavailableReason`；失败分支最前插入「标记 + Release + exclude + lastErr + continue」；成功分支（`NoteSuccess` 旁）调用 `MarkModelUsable(model)`；`noAccountError` 增加 `else if reason, ok := account.ModelUnusable(model, now); ok` 分支输出 `"%s 无此模型权限：%s"`。`pool.go`：`Pick` 的 capable 过滤改为「目录有能力且未标记」，全部有能力账号都被标记时直接 `ErrNoAccount`（不回退到全体候选）；affinity 快路径加同样检查。

`dashboard.html`：`renderCodeartsAccounts` 状态列在 guard 徽章后追加 `<span class="badge warn mini">模型受限</span>`（title 列出 model: reason）；为「模型受限」与 Task 3 的新设置标签在两套翻译词典补条目。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./internal/providers/codearts -count=1 && go test ./tests/dashboard -count=1`
Expected: PASS（现有 `TestCodeArtsModelIDCasingFallback` 必须仍绿：大小写回退成功时不标记）

- [ ] **Step 5: 提交**

```bash
git add internal/providers/codearts/account.go internal/providers/codearts/chat.go internal/providers/codearts/pool.go internal/web/dashboard.html internal/providers/codearts/model_unusable_test.go
git commit -m "feat(codearts): per-account model unavailability tracking"
```

### Task 3: 冷却参数可配置

**Files:**
- Modify: `internal/providers/codearts/config.go`（字段、normalize、configValues、patch 白名单）
- Modify: `internal/providers/codearts/pool.go`（`NoteError` 读配置；新增 `NoteTimedCooldown`、`NoteAuthFailure`、`cooldownConfig` 读取器）
- Modify: `internal/providers/codearts/account.go`（内存态 `authErrCount`，`NoteSuccess` 时清零）
- Modify: `internal/providers/codearts/chat.go`（credit/auth 分支按配置分流）
- Modify: `internal/web/dashboard.html`（两个 CodeArts 设置区各加 6 个数字输入；render/save 补字段；翻译条目）
- Test: `internal/providers/codearts/config_test.go`、`internal/providers/codearts/pool_test.go`、`internal/providers/codearts/chat_test.go`

**Interfaces:**
- Produces: Config 新字段 `SoftCooldownSeconds/ErrCooldownSeconds/ErrThreshold/CreditCooldownSeconds/AuthCooldownSeconds/AuthCooldownMaxSeconds`（json 键同名蛇形）；范围 0–3600 / 0–86400 / 1–100 / 0–86400 / 0–3600 / 0–86400。
- Produces: `(p *Pool) NoteTimedCooldown(a *Account, message string, cooldown time.Duration) error` — 设 `CoolUntil`、清 `ErrCount`、不 Disable。
- Produces: `(p *Pool) NoteAuthFailure(a *Account, message string) error` — 指数退避 `auth × 2^(n-1)`（n 为内存计数，封顶 6 次），上限 `auth_cooldown_max`；不 Disable。
- Consumes: `SetConfig`/`applySettings`/`SaveConfigForStation` 既有链路（新键加入 patch 白名单即自动生效）。

- [ ] **Step 1: 写失败测试**

- `config_test.go`：保存/读取回环（含范围钳制、非法值回退默认、默认值逐字断言 60/600/3/0/0/1800）；patch 里未知键被忽略。
- `pool_test.go`：`NoteError` 用自定义 soft/err/threshold（如 soft=5、threshold=2、err=7）断言冷却时刻按配置；soft=0 只记 last_error 不冷却。
- `chat_test.go`（Review Focus 6）：默认配置下积分耗尽仍走 `MarkCreditExhausted`（停泊）、401 仍 Disabled；配置 `credit_cooldown_seconds=120` 后积分耗尽设 CoolUntil≈now+120 且不 Disabled；配置 `auth_cooldown_seconds=30, max=90` 后两次 401 的 CoolUntil 呈 30→60 退避且账号不 Disabled、`NoteSuccess` 后计数清零。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/providers/codearts -run 'TestConfigCooldown|TestNoteErrorConfig|TestChatCooldownConfig' -count=1 -v`
Expected: FAIL（字段/方法未定义）

- [ ] **Step 3: 实现**

按 Interfaces 实现；`NoteError` 的 soft/default 分支改读 `cooldownConfig()`（照 `expiringPriorityEnabled` 的锁模式从 `p.cfg` 取值）；`chat.go` 的 `KindCreditExhausted`/`KindAuth` 分支按 §8 决定 3 分流；`account.go` 的 `NoteSuccess` 路径清 `authErrCount`（注意 `NoteSuccess` 在 pool.go，字段在 account 上）。dashboard 两个设置区各加 6 个输入（id 前缀 `setCodearts` / `setCodeartsIntl`），render/save 同步，空值回落默认。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./internal/providers/codearts -count=1 && go test ./tests/dashboard -count=1`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/providers/codearts/config.go internal/providers/codearts/pool.go internal/providers/codearts/account.go internal/providers/codearts/chat.go internal/web/dashboard.html internal/providers/codearts/config_test.go internal/providers/codearts/pool_test.go internal/providers/codearts/chat_test.go
git commit -m "feat(codearts): configurable cooldown parameters"
```

### Task 4: 收尾

- [ ] **Step 1: CHANGELOG（Unreleased 段追加 P1 三条）**

- [ ] **Step 2: 全量验证**

Run: `make check`
Expected: 全绿

- [ ] **Step 3: 提交**

```bash
git add CHANGELOG.md
git commit -m "docs: record p1 codearts stability changes"
```
