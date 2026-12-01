# P0 上游价格正确性（模型别名 auto + remote credits 真相）Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让国际版 `deepseek-v4.1-flash` 在实时目录存在原版时直发原版（享受免费价），并让 remote 目录的 `credits` 成为倍率真相。

**Architecture:** 在 provider 的 catalog 快照里新增 live model ID 集合（仅 remote 来源更新），`intlModelAlias` 升级为 provider-aware 的 auto 解析；`mergeCatalog` 增加 `source` 参数，`remote` 来源不再做 #774 免费降级保护。

**Tech Stack:** Go 1.26，标准库；现有 `internal/providers/workbuddy` 包内测试（`catalog_test.go`、`model_alias_test.go` 风格）。

**Spec:** `docs/superpowers/specs/2026-12-01-upstream-parity-design.md`（P0 部分）

## Global Constraints

- 只改 `internal/providers/workbuddy` 及其测试；不改 API 层、面板或其他 provider。
- `WB_INTL_MODEL_ALIAS` 语义：`0/false/no/off` = 永不映射；`1/true/yes/on/force` = 强制映射；其他（含未设置）= `auto`。
- live model ID 集合**只能**来自 remote `/v3/config` 的原始 `agents[].models` 列表；静态表、桌面缓存、合并后的目录都不能写入该集合。
- 无 live 集合时（进程刚启动、remote 从未成功）保留旧回退：映射到 `-sg`。
- 客户端可见模型 ID、API Key 白名单、用量 `requested_model` 继续使用逻辑 ID；只有出站 body 使用解析后的上游 ID。
- `mergeCatalog` 的 #774 保护只对 `source != "remote"` 生效；`modelPromotions` 叠加保持在 merge 之后执行。
- `make check` 必须全绿。

## Review Focus

1. 原版存在但已恢复付费（live 有 `deepseek-v4.1-flash` 且 `credits=x0.11`）：仍直发原版，不回退 `-sg` → Task 1 测试。
2. live 目录只有 `-sg`（原版下架）：auto 回退 `-sg`，计费与出站一致 → Task 1 测试。
3. remote 目录无 `credits` 字段的模型：不显示免费，也不崩溃 → Task 2 测试。
4. 桌面缓存/legacy 来源带 `x0.00`：#774 保护仍然生效（显示内置付费价）→ Task 2 测试。
5. 进程启动后 remote 从未成功（live 集合为空）：沿用 `-sg` 回退，不能因为空集合直发不存在的原版 → Task 1 测试。

---

### Task 1: Provider-aware auto 模型别名

**Files:**
- Modify: `internal/providers/workbuddy/model_alias.go`
- Modify: `internal/providers/workbuddy/provider.go`（新增 `liveModelIDs` 状态字段）
- Modify: `internal/providers/workbuddy/catalog.go`（remote fetch 成功后记录 live IDs）
- Test: `internal/providers/workbuddy/model_alias_test.go`
- Test: `internal/providers/workbuddy/catalog_test.go`（复用现有 fixture）

**Interfaces:**
- Produces: `(p *Provider) resolveIntlModelAlias(name string) string` — 出站模型解析的唯一入口，auto 逻辑在此。
- Produces: `(p *Provider) setLiveModelIDs(ids []string)` — catalog remote fetch 成功后调用，并发安全。
- Consumes: 现有 `intlModelAlias(name, realm)` 保留为包级函数（`0/1` 模式和无 provider 场景使用），新增 auto 分支时委托 provider 状态。
- 后续调用点（本任务内完成替换）：`chat.go` 的 policy 与 `sendChatOnce`、`probes.go`、`daily.go` 改为调用 `p.resolveIntlModelAlias(...)`。

- [ ] **Step 1: 写失败测试**

在 `model_alias_test.go` 增加用例，覆盖 Review Focus 1/2/5：

```go
func TestProviderIntlModelAliasAutoFollowsLiveCatalog(t *testing.T) {
	// provider := setupChatProvider(...) 既有 fixture；先不设 live IDs
	// 未设置 live IDs：回退 -sg
	// setLiveModelIDs(["DeepSeek-V4.1-FLASH", "hy3"]) 后：直发原名（大小写不敏感）
	// setLiveModelIDs(["deepseek-v4.1-flash-sg"]) 后：回退 -sg
	// WB_INTL_MODEL_ALIAS=1 时无视 live 集合强制 -sg
	// WB_INTL_MODEL_ALIAS=0 时无视 live 集合直发原名
	// realm 为 cn 时不改写
}
```

在 `catalog_test.go` 增加一个 remote payload 用例：remote 目录含原版时，`Models()` 之后 `resolveIntlModelAlias("deepseek-v4.1-flash")` 返回原名。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/providers/workbuddy -run 'TestProviderIntlModelAliasAuto' -count=1 -v`
Expected: FAIL（`resolveIntlModelAlias` / `setLiveModelIDs` 未定义）

- [ ] **Step 3: 实现**

`provider.go` 新增字段（`catalogStateMu` 保护）：

```go
liveModelIDs map[string]bool
```

`model_alias.go` 新增：

```go
func (p *Provider) resolveIntlModelAlias(name string) string
func (p *Provider) setLiveModelIDs(ids []string)
```

auto 分支：包级开关为 `auto` 时，`name` 小写存在于 `liveModelIDs` → 返回原名；否则按 `intlModelAliases` 回退。空集合视为"无 live 状态"，走回退。

`catalog.go` 的 `fetchRemoteCatalog` 成功路径（`markRemoteCatalog` 附近）调用 `p.setLiveModelIDs(ids)`，传入 `parseRemoteCatalog` 的原始 ids（不是 curated/merged 结果）。

把 `chat.go:254`、`chat.go:635`、`probes.go:96`、`daily.go:199` 的 `intlModelAlias(...)` 替换为 `p.resolveIntlModelAlias(...)`（daily.go 用所属 provider 实例）。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/providers/workbuddy -run 'TestProviderIntlModelAliasAuto|TestCatalog' -count=1`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/providers/workbuddy/model_alias.go internal/providers/workbuddy/provider.go internal/providers/workbuddy/catalog.go internal/providers/workbuddy/chat.go internal/providers/workbuddy/probes.go internal/providers/workbuddy/daily.go internal/providers/workbuddy/model_alias_test.go internal/providers/workbuddy/catalog_test.go
git commit -m "feat(workbuddy): auto intl model alias from live catalog"
```

### Task 2: remote 来源 credits 直接采信

**Files:**
- Modify: `internal/providers/workbuddy/catalog.go`（`mergeCatalog` 签名与调用点）
- Test: `internal/providers/workbuddy/catalog_test.go`

**Interfaces:**
- Produces: `mergeCatalog(primary []catalogEntry, realm string, extras bool, source string) []catalogEntry` — `source` 为 `"remote"` / `"cache"` / `"legacy"` / `"bundled"`。
- `applyActiveModelPromotions` 调用位置与顺序不变。

- [ ] **Step 1: 写失败测试**

在 `catalog_test.go` 增加表驱动用例，覆盖 Review Focus 3/4：

```go
func TestMergeCatalogRemoteCreditsAreTruth(t *testing.T) {
	// remote + live x0.00 + 静态 x0.11 → 结果 x0.00
	// cache + live x0.00 + 静态 x0.11 → 结果 x0.11（#774 保持）
	// remote + live 无 credits 字段 + 静态 x0.11 → 结果 x0.11（不显示免费）
	// remote + live 无 credits 字段 + 静态无 credits → 无 credits 字段，不标记 free
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./internal/providers/workbuddy -run TestMergeCatalogRemoteCredits -count=1 -v`
Expected: FAIL（`mergeCatalog` 无 source 参数，编译错误即失败）

- [ ] **Step 3: 实现**

`mergeCatalog` 增加 `source string` 参数；#774 删除分支加 `source != "remote"` 条件。更新全部调用点：`fetchRemoteCatalog`/`RefreshCatalog` 传 `"remote"`，`readDesktopCatalog` 传 `"cache"`/`"legacy"`，`chat.go` 与 `FreeModelIDs` 的兜底传 `"bundled"`。

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./internal/providers/workbuddy -count=1`
Expected: PASS（含既有 promotions 测试）

- [ ] **Step 5: 提交**

```bash
git add internal/providers/workbuddy/catalog.go internal/providers/workbuddy/catalog_test.go
git commit -m "feat(workbuddy): trust remote catalog credits"
```

### Task 3: 全量验证与收尾

**Files:**
- Modify: `CHANGELOG.md`（新增 Unreleased 段）

- [ ] **Step 1: 全量验证**

Run: `make check`
Expected: 全绿

- [ ] **Step 2: 手动冒烟（可选，若有本地 58788 环境）**

`/v1/models?realm=intl` 刷新后确认 `deepseek-v4.1-flash` 为 `x0.00`；发起一次真实 chat 观察出站模型不再强制 `-sg`（日志/用量 `model` 字段）。若环境不可用，跳过并在交付说明中注明。

- [ ] **Step 3: 提交**

```bash
git add CHANGELOG.md
git commit -m "docs: record p0 upstream parity changes"
```
