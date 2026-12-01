# 上游 WorkBuddy2API-Hub 功能移植设计

- 日期：2026-12-01
- 状态：待批准
- 来源：[`niyouqianma/workbuddy2api-hub`](https://github.com/niyouqianma/workbuddy2api-hub) v2.3.7（MIT）
- 目标代码：本仓库 Go v2

## 1. 意图

把上游 Hub 最近版本中**对我们有价值**的机制移植到 Go v2，优先修复会直接产生费用或误告警的问题，再提升账号稳定性、请求兼容性和产品能力。

上游是 Python 单进程实现，本仓库是 Go 多 provider 实现；只移植行为、算法和接口语义，不直接复制 Python 代码。

## 2. 范围

### P0：价格与目录正确性（最优先）

1. **国际版模型别名自动判断**
   - 当前：`deepseek-v4.1-flash` 默认强制发往 `deepseek-v4.1-flash-sg`，即使实时目录里原版存在且免费。
   - 目标：默认 `auto`。
     - 实时 `/v3/config` 存在原版 → 直发原版。
     - 实时目录没有原版、只有 `-sg` → 回退到 `-sg`。
     - `WB_INTL_MODEL_ALIAS=0` 永不映射；`=1` 强制映射。
   - 必须使用**原始 live model IDs**，不能使用合并后的静态目录（静态表始终包含原版）。
   - 覆盖 chat、Responses、Anthropic Messages、probe、daily activity 等所有出站路径。

2. **实时目录 credits 作为 remote 来源的真相**
   - 当前 v2.10.4 只让 `modelPromotions` 生效；`mergeCatalog` 对非促销的 live `x0.00` 仍保留 #774 占位价保护。
   - 目标：`source == "remote"` 时直接采信 live `credits`；本地缓存、legacy、内置快照继续保留 #774 保护。
   - `modelPromotions` 继续作为补充，用于 live 目录没有改 credits、但促销表明确免费的场景。

### P1：CodeArts 账号稳定性

3. **账号 × 模型不可用状态**
   - 新增按 `(account UID, model)` 的不可用结论，默认 TTL 30 分钟。
   - 识别：`TM.000010051` / 无权调用该模型 / `INFERHUB.002002009` / 未注册 / 福利未领取等。
   - 只排除该账号的该模型，不冷却整个账号；成功调用该模型后清除该结论。
   - 面板/health 可观测，不泄漏凭证。

4. **连接层错误不冷却账号**
   - TLS reset、`Remote end closed`、超时、连接拒绝等归类为连接层错误。
   - 只换号并记录轻量 last_error，不给账号级 cooldown。
   - 真正的上游业务错误仍按现有规则处理。

5. **CodeArts 冷却参数可配置**
   - 新增：`soft_cooldown_seconds`、`err_cooldown_seconds`、`err_threshold`、`credit_cooldown_seconds`、`auth_cooldown_seconds`。
   - 默认值与当前硬编码值一致，不改变现有安装行为。
   - 设置页可编辑并校验范围。

### P2：请求兼容与积分调度

6. **11-128 内容抢救**
   - 上游返回 `400/403`、`code 11-128` / `unapproved channel` 时，按三阶段重试：
     1. `split_system`
     2. `strip_system`
     3. `neutral_minimal`
   - 使用独立预算，不消耗换号次数，不触发账号冷却。
   - 成功后才按 `(realm, model, prompt_mode, system, tools)` 指纹缓存 30 分钟；缓存命中后仍被拦时立即失效并回退原文。
   - `custom` prompt 模式不参与抢救。

7. **模型 6004 逐级降级链**
   - 支持手工 `model -> [fallback...]` 映射，可选自动免费优先。
   - 单次请求最多 3 跳，过滤虚拟别名、避免环、兼容 `-sg` 出口别名、遵守 API Key 模型白名单。
   - 用量记录保留请求模型和实际服务模型，计费按实际模型归因。
   - 默认关闭。

8. **临期积分优先加固**
   - 使用 `expire_time` 实时计算剩余秒数，快照 `days_left` 只作旧数据兜底。
   - 权重改为 `sqrt(窗口秒数/剩余秒数) × (1 + log10(1+剩余量))`，设上限。
   - 增加窗口边缘淡入带和 60 秒单账号份额上限（默认 70%，0 = 不限）。
   - `/health` 暴露脱敏的临期优先级与 10 分钟 429 计数。

### P3：产品/API 能力

9. **MCP 服务端点**：`POST /mcp`，MCP 2025-06-18 无状态 JSON-RPC 子集，工具复用现有模型/媒体链路。
10. **文本嵌入**：`POST /v1/embeddings`，使用上游 `bge-m3`，遵守 Key/账号/额度边界，默认关闭。
11. **图片去水印**：`POST /v1/images/strip-watermark`，仅 PNG，本地裁掉底部纯白留白，默认关闭。
12. **面板全量备份/恢复**：账号、设置、API Key、用量流水打包 ZIP；导入先校验，重启时恢复，保留恢复前数据。
13. **Claude 直连别名与推理档位归一化**：`claude-*` → 真实模型；`xhigh/ultra` → `max`（模型自己声明时保持原样）；默认关闭。
14. **Key 累计积分额度**：按 Key 统计已入账积分，达到上限后拒绝新请求；默认不限。
15. **入站 IP/CIDR 黑名单**：设置页配置，入口按可信反代解析后拒绝，返回 `403 ip_blocked`；health/面板豁免。

## 3. 非目标

- 不移植上游的 Python 单文件结构、Tailwind/控制台重构、NAS/OpenWrt 打包、日志前端 CPU 修复等与 Go v2 无关的内容。
- 不改变现有通知事件语义、账号凭证格式、API Key 格式和 provider 协议。
- 不把上游 Python 代码直接复制进本仓库。
- P3 功能默认关闭，未配置时行为与当前版本一致。
- 不在本设计阶段部署生产；每个阶段单独发布。

## 4. 方案选择

### 方案 A：一次性大分支全部实现

- 优点：一次发布。
- 缺点：变更面过大，P0 的价格修复会被 P3 的产品功能拖延；回归定位困难。
- 结论：不采用。

### 方案 B：按阶段拆 PR、按阶段发布（推荐）

- P0 先发一个小版本，立即停止免费模型被计费。
- P1 独立版本，聚焦 CodeArts 稳定性。
- P2 独立版本，聚焦请求兼容和积分调度。
- P3 按子功能拆 PR，默认关闭。
- 优点：每阶段可验证、可回滚；P0 不被大功能阻塞。
- 缺点：版本数量增加。

### 方案 C：只做核心 5 项

- 优点：工作量最小。
- 缺点：与“都做”的目标不符。
- 结论：不采用。

采用方案 B。

## 5. 关键设计决定

### 5.1 国际版别名

- 在 provider catalog 状态中保存**原始 live IDs**（仅 remote 来源更新，不从静态表推导）。
- `intlModelAlias` 变为 provider-aware；无 live 状态时保留旧回退映射，避免首次启动行为突变。
- 客户端可见模型 ID、Key 白名单和用量 `requested_model` 仍使用逻辑 ID；仅出站 body 使用解析后的上游 ID。
- `WB_INTL_MODEL_ALIAS` 支持 `0/1/auto`，默认 `auto`。

### 5.2 remote catalog

- `mergeCatalog` 增加 source 参数。
- `remote` 不做 #774 降级；`cache/legacy/bundled` 保留。
- `applyActiveModelPromotions` 保持在 merge 后执行，作为促销表的补充覆盖。

### 5.3 CodeArts 账号×模型

- 状态保存在内存 + 账号状态文件（可选持久化），TTL 默认 30 分钟。
- `Pick` 先按 `HasModel` 过滤，再按 `(uid, model)` 不可用表过滤。
- 不可用原因不写入账号级 `last_error`，避免通知误报。
- 连接层错误只写 `last_error`，不设置 `CoolUntil`。

### 5.4 抢救与降级

- 抢救在 provider 请求层执行，位于协议转换之后、换号循环之前；每次请求独立预算。
- 6004 降级在模型选择层执行，复用现有 `free_model_credit_fallback` 和 realm fallback 的边界。
- 两者都不得绕过 API Key 模型白名单和账号白名单。

### 5.5 P3 产品能力

- 全部默认关闭；API 路由存在但未启用时返回明确的 403/404。
- MCP/embeddings/watermark 复用现有媒体、usage、limits 服务，不新建第二套计费。
- 备份/恢复复用现有数据目录和更新备份机制，不覆盖正在使用的数据。

## 6. 测试与发布

- 每个功能先写失败测试，再实现；覆盖成功、边界、禁用、错误路径。
- P0/P1 每阶段运行 `make check`；涉及 dashboard 的改动运行 dashboard JS 测试。
- P2 的抢救/降级增加真实链路或 fake upstream 集成测试。
- P3 每项单独测试；MCP 增加 JSON-RPC 错误边界测试。
- 发布顺序：P0 → P1 → P2 → P3；每阶段独立 PR、独立版本、独立回滚容器。
- 生产部署只在阶段完成后执行；DH 不可达时单独记录，不阻塞其他节点。

## 7. 验收

- P0：US 请求 `deepseek-v4.1-flash` 不再落到 `-sg` 计费；`/v1/models` 与 live 价格一致。
- P1：单个模型无权限/连接抖动不再让整号冷却；面板能看到账号×模型不可用状态。
- P2：11-128 请求可自动抢救；6004 可按配置降级；临期积分权重有上限和可观测性。
- P3：各功能默认关闭，开启后通过对应 API 集成测试。
- 全量 `make check` 通过；每阶段发布后 health/account/scheduler 状态不变。

## 8. 已决定的实现口径

以下为 builder 级决定；如果与你的预期不同，请在批准前指出。

1. **P3 全做**：MCP、embeddings、去水印、备份/恢复、Claude 别名、Key 累计积分、IP 黑名单全部纳入；每项默认关闭或默认不限制，避免升级即改变行为。
2. **P0 别名**：默认 `auto`，按原始 live `/v3/config` 的模型 ID 是否存在判断，不按价格判断；原版存在但已恢复付费时仍直发原版，只有原版不在 live 目录时才回退 `-sg`。启动后尽量预热目录；预热失败时沿用旧的 `-sg` 回退。
3. **P1 冷却默认值**：`soft_cooldown_seconds=60`、`err_cooldown_seconds=600`、`err_threshold=3` 保持现有行为；`credit_cooldown_seconds=0`、`auth_cooldown_seconds=0` 默认关闭，保持当前“积分停泊/认证终止”路径，只有显式配置后才启用可恢复冷却。`auth_cooldown_max_seconds` 一并加入。
4. **P1 连接层错误**：传输/egress 错误（TLS reset、Remote closed、超时、连接拒绝，以及标记 `Egress` 的 502/503/504）只换号并记录 `last_error`，不增加 `err_count`、不设置账号 cooldown；非 egress 的上游业务 5xx 仍按现有三振规则处理。
5. **P1 账号×模型**：只有明确的“账号无权/未注册/福利未领取”才写不可用表；仅目录缺失模型时保留现有候选回退，避免旧目录把模型整体下线。全部账号都明确不可用时返回可读原因，不再无限重试。
6. **P2 默认值**：11-128 抢救、6004 降级链都默认关闭；抢救适用于 Chat、Responses、Messages，provider 读取设置里的 prompt mode；6004 配置为全局 `model_fallback`，触发 6004 或整池模型冷却，手工链优先，可选自动免费优先，最多 3 跳。
7. **P3 MCP**：先实现上游的 6 个媒体工具（模型列表、生图、改图、生视频、查视频、去水印），使用现有 `/v1` API Key、账号白名单、并发和计费链路；文本聊天工具不在本期。
8. **P3 embeddings**：使用 WorkBuddy 的 `bge-m3`，按 Key 绑定的 realm 选池；usage 记 `kind=embedding`，按上游返回计费，失败不影响聊天。
9. **P3 备份**：ZIP 包含账号、设置、API Key、完整用量流水和通知配置；因为包含明文凭证，只允许面板会话下载，临时文件 0600、不写日志、不缓存；恢复前自动保留一份 `previous` 快照，恢复采用替换而非合并。默认不加密，若需要密码加密另开需求。
10. **P3 IP 黑名单**：默认只信任回环反代；新增 `trusted_proxies` CIDR 配置，只有来自可信代理的连接才采信 `X-Real-IP` / `X-Forwarded-For`；直连使用 `RemoteAddr`。`/health`、`/healthz`、面板登录/静态资源豁免，`/v1` 与 `/mcp` 不豁免。
11. **P3 Claude/额度**：Claude 别名和 effort 归一化默认关闭；Key 累计积分额度默认 0（不限），在并发槽之前检查，统计异常时放行。

