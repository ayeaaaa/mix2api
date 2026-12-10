# 上游 WorkBuddy2API-Hub v2.5.0 差异移植设计（P4）

- 日期：2026-12-09
- 状态：已批准方向，待分阶段执行
- 来源：[`niyouqianma/workbuddy2api-hub`](https://github.com/niyouqianma/workbuddy2api-hub) v2.5.0（MIT）
- 基线：本仓库已完成 v2.3.7 的 P0–P3 移植（v2.12.1）
- 目标代码：本仓库 Go v2

## 1. 意图

v2.3.7 之后上游新增了 Raccoon 完整出口、云端检索、身份版本、协议兼容和一批 CodeArts/统计/媒体护栏。P4 只移植**行为、接口语义和必要的数据结构**，不复制 Python 实现，也不引入 Python 运行时依赖。

原则：

- 每阶段独立 PR、独立版本、独立回滚。
- 新能力默认关闭或保持非限制性；升级不改变现有账号、用量、调度和计费行为。
- 复用现有 provider、media、usage、settings、MCP 链路，不新建第二套计费。
- 不在网关侧伪造上游能力；上游没有的接口不做假实现。
- 官方 release 镜像部署；保留账号/用量/回滚容器/compose 备份。

## 2. 差距总览

| 上游版本 | 能力 | 当前状态 | P4 处理 |
|---|---|---|---|
| v2.3.8 | `agentic_search` 云端深度检索 | 未实现；现有 web tools 是本地搜索 | P4b |
| v2.3.8 | Key 模型选择器纳入媒体/嵌入模型 | 部分；嵌入未发布 | P4d（媒体部分） |
| v2.3.9 | 面板改密 401 竞态 | Go 版无同构实现 | 非目标 |
| v2.3.10 | 远程目录自动拉取开关 | 未实现 | P4f |
| v2.3.10 | settings.json 损坏/BOM 防覆盖 | 未系统实现 | P4f |
| v2.3.10 | TLS 桥 CONNECT 超时误杀 | Go 桥不同构 | 非目标 |
| v2.3.10 | 配额扫描 401 / logstore 队列 | Go 版不同构 | 非目标 |
| v2.4.0 | CodeArts 积分明细 | 已有 statistics/plugin 与 delivery | 已完成 |
| v2.4.0 | CodeArts 推理强度记录 | 已有 effort 透传 | 已完成 |
| v2.4.1 | 桌面 5.11.7 / CLI 2.176 + `X-Client-*` | 默认 5.9.4 / 2.165，缺三头 | P4c |
| v2.4.1 | 品牌词清洗只作用于 system/developer | 需核对/收窄 | P4c |
| v2.4.1 | 全池并发满返回 429 `pool_busy` | 部分路径仍可能是 503 | P4c |
| v2.4.1 | MCP 只读预检工具 | 只有 6 个媒体工具 | P4d |
| v2.4.2 | 流式 usage 帧严格客户端兼容 | 需核对/补齐 | P4c |
| v2.4.2 | 单账号 `reserveCreditsOverride` | 未实现 | P4c |
| v2.4.3 | CodeArts 随机 state OAuth 兑换 | 未确认 | P4f |
| v2.4.3 | 远程目录补全/生成型模型过滤 | P0 部分覆盖 | P4f |
| v2.4.3 | CodeArts 同名模型估价 | 未实现 | P4d |
| v2.4.3 | 统计模型别名归并 | 未实现 | P4d |
| v2.4.3 | 跨出口回退链 + 模型翻译 | 只有 intl→cn 简单回退 | P4e |
| v2.4.3 | 用量页按出口筛选 | 未实现 | P4d |
| v2.4.5 | 图片格式兼容转换 | 未实现 | P4e |
| v2.4.5 | CodeArts 5xx 透传 + 一次退避 | 部分 | P4f |
| v2.4.5 | 免费模型 reserve 豁免 | 已有 | 已完成 |
| v2.4.5 | CodeArts 上下文/图片预算 | 未实现 | P4f |
| v2.4.5 | CodeArts 流中 param invalid → 429 | 未实现 | P4f |
| v2.5.0 | Raccoon 原生第四出口完整能力 | 基础文本出口已有；缺媒体/认证加固/UI | P4a |

## 3. 分阶段范围

### P4a：Raccoon v2.5.0 完整出口

现状：本仓库已有 `internal/providers/raccoon` 的 OAuth、auth.json 导入、聊天、模型、积分、任务；`Capabilities()` 为空，媒体未接入。

目标：

1. 实现 `providers.MediaProvider`：
   - `GenerateImage` / `EditImage`，支持 JSON 与 multipart。
   - 图片尺寸夹紧到 3840 / 3840x2160。
   - `MediaModels` 返回 Raccoon 目录中的图/视频模型标签。
   - 复用 media service 的账户、额度、任务和 usage 链路。
2. 认证加固：
   - 凭证粘贴导入：完整 JSON、回调 URL、`ac_...`、裸 JWT、`refresh_token`。
   - 单飞续期、30 天 IAM 会话到顶检测、`/iam/confirm`、`/devices_current_bind`。
   - `session_capped` 状态可观测，不泄露凭证。
3. 协议：
   - `/model_catalog` 实时目录发现。
   - SSE 首帧预读拦截。
   - `title` 转 `X-RACCOON-Title`（UTF-8 安全）。
   - 思考模型剥离 `temperature`。
   - `min_output_tokens` 兜底、`max_tokens` 范围错误自动夹紧重发一次。
4. 设置/UI：
   - `raccoon.media_enabled` 默认 false。
   - 看板 Raccoon 卡片、账号池、登录/导入、积分明细、媒体开关。
5. 回退/估价：
   - Raccoon 纳入跨出口回退候选；`raccoon_pricing_estimate` 默认 false。

验收：

- 未开启 media 时行为不变；开启后 `/v1/images/generations`、`/v1/images/edits` 可用。
- 登录/导入/续期/设备绑定错误可读且不泄漏凭证。
- 聊天、Responses、Messages、媒体四类路径共用同一账号池与用量。

### P4b：Agentic Search 云端检索

目标：

- 新增 web tools provider `agentic`，对接上游 `/agenttool/v1/agentic_search` SSE。
- 把带引用的综述和来源映射为现有 `web_search` 工具结果；综述正文只挂首条，避免按来源复制。
- 支持 realm 绑定、API Key 账号白名单、换号/冷却、超时 120s/300s。
- 设置项 `web_search_backend = local|agentic`，默认 `local`；`agentic` 默认关闭。
- 现有本地 DuckDuckGo/Bing/Wikipedia 链路保留为 fallback。

验收：

- `agentic` 关闭时行为与当前完全一致。
- 开启后 `web_search` 返回来源与引用；上游 429/5xx 不烧账号池。
- 失败时回退本地搜索或返回明确错误，不伪造来源。

### P4c：身份、协议与账号级额度

1. 身份版本：
   - 桌面 intl `5.11.7`，desktop CLI `2.176.0`。
   - 国际/国内桌面出站统一补 `X-Client-Version`、`X-Client-Platform`、`X-Client-Product`。
   - 保留现有版本覆盖字段；新默认值需回归测试。
2. 品牌清洗作用域：
   - 只在 system/developer 做全局品牌词缩减；user/assistant/tool 正文和工具描述保留原文。
   - 不改变现有 11-128 抢救和指纹清洗。
3. 并发满：
   - 全池在途并发满、固定账号等待超时统一返回 `429 pool_busy` + `Retry-After: 5`。
   - 不把并发忙伪装成 503。
4. 流式 usage 帧：
   - 结束前 usage 帧使用空 delta `choices:[{index:0,delta:{},finish_reason:null}]`。
   - 丢弃上游空 choices 纯 usage 壳帧，保留错误帧。
5. 单账号保留积分：
   - `reserveCreditsOverride`：null/空 = 继承全局；0 = 不保留；正整数 = 自定义。
   - 面板账号表增加输入列，落盘并立即重算；导入/重登保留该字段。

验收：

- 旧账号无 override 时行为不变。
- 并发满返回 429，严格客户端能解析 usage 帧。
- 身份头只影响出站，不改变客户端可见模型/用量。

### P4d：MCP 预检、统计别名与估价

1. MCP 新增只读工具：
   - `get_credit_balance({realm?})`：复用本地积分快照，零上游请求。
   - `get_model_remaining({model?, realm?})`：复用 24h 剩余估算，支持模糊模型名与 realm 筛选。
   - 遵守 Key 出口绑定、账号白名单、账号名脱敏；不计费。
2. 统计模型别名：
   - `stats_model_aliases` 默认空表；只影响用量聚合，`recent_usage` 保留原 id。
3. CodeArts 估价：
   - `codearts_pricing_estimate` 默认 false；开启后剥离 `-1017`/`-9999` 后缀按同名模型估价。
4. 用量页出口筛选：
   - `/usage/board` 增加 `realm` 参数与分区缓存；面板顶栏增加“全部/国际/国内/CodeArts/Raccoon”。

验收：

- MCP 预检不产生上游请求和用量行。
- 统计别名不改变原始请求记录。
- 估价关闭时仍显示 `codearts:unpriced`。

### P4e：跨出口回退链、模型翻译与图片格式

1. 跨出口回退链：
   - `realm_fallback_chain` 默认关闭；支持显式链、去重、出口目录门禁。
   - `resolve_exit_model` 处理 CodeArts `-1017` 等后缀到互备模型的翻译。
   - 透传 API Key `allowed_accounts` 到每条开流分支。
2. 图片格式转换：
   - `image_format_policy=auto`：TIFF/SVG/AVIF/HEIC/HEIF/BMP/JP2/ICO/TGA → PNG/JPEG。
   - 32MB / 40MP / 超时防炸弹；失败 415。
   - 覆盖 WorkBuddy intl/cn、CodeArts、Raccoon 媒体入口。
   - 外部转换器不可用时明确报错，不静默传原图。

验收：

- 回退链关闭时行为不变；开启后只回退到目录中真实存在的模型。
- 图片转换失败不会把原格式透传给上游；成功时 MIME 与魔数一致。

### P4f：CodeArts 与目录/配置加固

1. CodeArts 5xx：
   - 上游 5xx 原样透传，仅一次退避重试，不打账号冷却。
2. CodeArts 上下文/图片预算：
   - `_fit_context_window` 冷启动兜底与输出预留。
   - 单请求 base64 图片总量 >9.5 MiB 提前 400。
3. CodeArts 流中 `param is invalid`：
   - 流启动后收到拒绝 → 429 `UPSTREAM_STREAM_REJECTED`，触发退避/软冷却；首包仍 400。
4. CodeArts 随机 state OAuth：
   - 支持 72 位 hex state 的 pending PKCE 兑换，失败保留会话。
5. 目录/配置：
   - `catalog_remote` 开关（默认开，关闭时回放 archive，保留 live IDs）。
   - settings.json BOM/损坏防覆盖；损坏时拒绝写并暴露状态。
   - 远程目录补全与生成型模型过滤。

验收：

- 5xx/上下文/图片预算错误不误伤健康账号。
- 关闭远程目录后重启仍保留免费原版别名状态。
- 损坏 settings 不被空配置覆盖。

## 4. 非目标

- 不移植 Python 启动器/`__main__` 模块身份、logstore 队列、OpenWrt 打包等 Python 特有实现。
- 不重新开启已关闭的 embeddings PR。
- 不新增浏览器代理字段，不伪造 realm-wide hold。
- 不改变现有账号、用量、API Key、调度状态；P4 只做增量。

## 5. 默认值与安全

- Raccoon media、agentic search、跨出口回退链、CodeArts 估价、统计别名默认关闭。
- 单账号 reserve override 默认 null（继承）。
- 图片格式转换默认 auto（非限制性）；转换器缺失时明确 415。
- 身份版本升级默认生效，但保留面板覆盖；发布前用真实账号做一次出站冒烟。
- 所有新接口复用现有 API Key、账号白名单、并发、用量和脱敏边界。

## 6. 发布与回滚

- 每个 P4 子阶段独立 PR，基于最新 `main`，不堆叠跨阶段依赖。
- 每个子阶段独立 `make check`、dashboard JS/路由契约、provider 单测。
- 发布顺序：P4a → P4b → P4c → P4d → P4e → P4f；每阶段独立版本和回滚容器。
- 部署保留 accounts/usage/scheduler/rollback/compose 备份；DH 不可达时跳过并记录。
- 任一阶段失败只回滚该阶段镜像，不回滚账号/用量数据。

## 7. 总体验收

- `make check` 全绿。
- 默认关闭的新能力不改变现有请求、计费和调度。
- Raccoon 媒体、agentic search、身份头、MCP 预检、reserve override、跨出口回退、图片格式、CodeArts 护栏各有独立测试。
- 发布后至少验证：国际版免费模型仍 `x0.00`、CodeArts 健康账号不被 5xx 误冷却、Raccoon 媒体开关关闭时 404/403 符合约定。
