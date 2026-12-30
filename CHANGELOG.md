# Changelog

All notable changes to this project are documented here. The format follows
Keep a Changelog and the project uses semantic versioning.

## [2.18.1] - 2026-12-30

### 中文

#### 修复

- 设备 token 推送写入：`SetPushedDeviceToken` / `ClearPushedDeviceToken` 改为
  基于磁盘最新 `.wb-device-tokens.state` 合并，避免 5 秒缓存覆盖外部 feeder
  更新；写入前克隆缓存状态，避免并发读取的数据竞争。
- 稳定 `harnessMetadata.contextWindowId`：改为由会话 seed（进程启动时间 +
  SHA-256）确定性生成 UUIDv7 形状，同一会话跨轮次/重试保持一致，不同会话不同；
  覆盖 chat、daily chat、CLI 与桌面 profile。
- `WB_DESKTOP_CHAT_COMPAT` 优先级：环境变量覆盖持久化设置（仅 `1` 启用，
  其他值包括 `0` 关闭）；持久化 `desktop_chat_compat` 支持旧顶层配置回退；
  Agentic Search 的浏览器兼容头也遵循持久化 compat 设置。
- OAuth 登录设备 token：`auth/state` 与 `auth/token` 请求按 realm gate +
  登录环境变量/文件/全局解析发送 `X-Device-Token`，保存在登录会话并持久化到
  账号 `deviceToken`；profile 请求不携带该头。
- Raccoon 每日积分探测：`daily_point_claim.enabled` 必须为严格布尔 `true`，
  不再接受字符串 `"true"`。
- 加固：14017 试用激活成功后清理旧 rate error（按字段比较副本指针），激活请求
  失败时清理受影响账号空闲连接；WorkBuddy 免费模型匹配改为大小写不敏感。

### English

#### Fixed

- Device-token push writes: `SetPushedDeviceToken` / `ClearPushedDeviceToken`
  now merge against the fresh on-disk `.wb-device-tokens.state` instead of the
  5-second read cache, so external feeder updates are not clobbered; cached
  state is cloned before mutation to avoid data races with concurrent readers.
- Stable `harnessMetadata.contextWindowId`: now derived deterministically from
  the conversation seed (process-start time + SHA-256) in UUIDv7 shape, so the
  same conversation stays stable across turns/retries while different
  conversations differ; wired through chat, daily chat, CLI, and desktop
  profiles.
- `WB_DESKTOP_CHAT_COMPAT` precedence: the environment variable now overrides
  the persisted setting (`1` enables; any other value including `0` disables);
  persisted `desktop_chat_compat` also falls back from the legacy top-level
  settings key; Agentic Search browser headers honor the persisted compat
  setting.
- OAuth login device token: `auth/state` and `auth/token` requests send
  `X-Device-Token` resolved through the realm gate plus login env/file/global
  layers, store it on the login session, and persist it into the account's
  `deviceToken`; the profile request omits the header.
- Raccoon daily points probe: `daily_point_claim.enabled` must be the strict
  boolean `true`; the string `"true"` is no longer accepted.
- Hardening: clear the stale rate error after successful 14017 trial
  activation (compare copied error fields instead of pointer identity), drop
  the affected account's idle connections on activation request failures, and
  match WorkBuddy free models case-insensitively.

## [2.18.0] - 2026-12-29

### 中文

#### 新增

- CodeArts 短有效期 refresh token 保活：`Keepalive` 解析 refresh token JWT 的
  `exp`（60 分钟提前量），同时检查 access token 的 30 分钟提前量；到期前强制
  刷新并保留原有校验与单飞行为，避免 refresh token 早于 access token 过期。
- Raccoon 风控与额度：`200108`/`200109` 等风控业务码按账号级冷却 12/4 小时；
  积分/额度耗尽冷却 12 小时；业务码分类覆盖 402、14018、1000007、内容审核、
  会话失效、限流等；新增 `hourly_limit`（默认 0，最大 50，支持
  `WB_RACCOON_HOURLY_LIMIT`）滚动 1 小时预算并在耗尽时返回 429 与
  `Retry-After`/`reset_at`；面板支持配置。
- Raccoon 每日积分改为只探测 `setting_info.daily_point_claim`（`claimed` /
  `claimable` / `pending` / `unbound`），不再调用 desktop/mobile 登录奖励
  接口；面板文案和状态展示同步更新。
- WorkBuddy 调度：下线 `workbuddy-daily-activity` 定时任务，活跃上报仅保留 CN；
  `/scheduler` 的 `daily_chat` 标记为 retired；手动 `/accounts/daily-chat*`
  接口保留兼容。
- WorkBuddy 5.13.x 身份与设备 token：桌面端默认国际版 5.13.4 / 国内版 5.13.2，
  CLI 2.192.0、VSCode 5.1.46889733、Node v22.21.1；更新 UA/平台标识、兼容
  请求头与 body 扩展字段；设备 token 支持五层解析、5 秒缓存、128 KiB 上限、
  `.wb-device-tokens.state` 推送状态文件及 `/settings/device-token` 管理接口，
  国际版默认关闭并可通过 `device_token_intl` 开启。
- WorkBuddy refresh 安全：持久化 `uncertainRefreshDigest` /
  `uncertainAccessRejected`，刷新结果不确定时阻止重放一次性 refresh token；
  access token 仍有效时可继续服务，失效或被拒后要求重新授权。
- CodeArts 积分耗尽：默认 600 秒起指数退避（600→1200→2400→3600 秒），显式
  配置 0 时保持停用；单次请求最多探测 4 个积分耗尽账号；全池耗尽统一返回
  429 并携带 `Retry-After`/`reset_at`。
- 按账号隔离 HTTP transport：`transport.Client` 新增按 UID + 规范化代理的
  256 槽 LRU transport 池（每账号 16/6 空闲连接上限），传输失败仅丢弃受影响
  账号的空闲连接，覆盖 WorkBuddy、CodeArts 与 Raccoon 的请求路径。
- WorkBuddy / CodeArts `11133` 历史工具调用与 schema 加固：丢弃参数 JSON
  被截断的历史 `tool_calls` 及配对 `tool` 结果（保留 legacy `function_call`），
  将 `\uXXXX`/代理对转换为 RE2 `\x{...}` 并移除 RE2 不支持的 pattern。
- WorkBuddy 429/14018（及 402）余额保护：付费模型停放到下一个 04:00 CST，
  免费模型保持可用；积分刷新转正后提前解除停放。国际版 14017 自动执行海外
  区域登记与一次性试用领取，10 分钟冷却、成功重试一次，CN 不触发。
- Raccoon thinking 元数据：解析目录 `params.raccoon_thinking`，输出
  `reasoning_efforts` / `reasoning_can_disable` / `reasoning_default_effort`，
  并将 `reasoning_effort` / `reasoning` / `thinking` / 显式
  `raccoon_thinking_level` 映射到上游 `raccoon_thinking_level`（存在
  `level_4`+`level_5` 时 `high` 映射到 `level_4`，`max` 映射到 `level_5`；
  不可关闭模型回退到最低档位）。

#### 修复

- 修复 `desktop_chat_compat` 设置未写入配置和平台设置 contributor 白名单的问题。
- WorkBuddy 14018/402 的 04:00 CST reset 元数据改用 provider 时钟，避免依赖
  真实系统时间。
- 修复 CodeArts 短有效期 refresh token 早于 access token 过期导致保活失败。

### English

#### Added

- CodeArts short-lived refresh-token keepalive: `Keepalive` parses the refresh
  token JWT `exp` (60-minute skew) alongside the 30-minute access-token skew;
  it force-refreshes before expiry while preserving validation and single-flight
  behavior, so refresh tokens do not expire before the access token.
- Raccoon risk and quota handling: `200108`/`200109` and related risk codes cool
  the account for 12/4 hours; quota/credit exhaustion cools for 12 hours;
  business-code classification covers 402, 14018, 1000007, content moderation,
  dead sessions, and rate limits; adds `hourly_limit` (default 0, max 50,
  `WB_RACCOON_HOURLY_LIMIT`) with a rolling one-hour budget and 429
  `Retry-After`/`reset_at`; panel configuration added.
- Raccoon daily points are now probe-only via `setting_info.daily_point_claim`
  (`claimed` / `claimable` / `pending` / `unbound`), with no desktop/mobile
  login-grant calls; panel wording and status display updated.
- WorkBuddy scheduler: retire `workbuddy-daily-activity`, restrict activity
  reporting to CN, and mark `/scheduler` `daily_chat` retired; manual
  `/accounts/daily-chat*` endpoints remain for compatibility.
- WorkBuddy 5.13.x identity and device tokens: desktop defaults are 5.13.4 intl
  / 5.13.2 CN, CLI 2.192.0, VSCode 5.1.46889733, Node v22.21.1; UA/platform
  values, compat headers, and body extras updated; device tokens support a
  five-layer resolver, 5-second cache, 128 KiB cap, `.wb-device-tokens.state`
  push state file, and `/settings/device-token` management routes, with intl
  disabled by default and enabled via `device_token_intl`.
- WorkBuddy refresh safety: persist `uncertainRefreshDigest` /
  `uncertainAccessRejected` to prevent replaying a one-time refresh token after
  an ambiguous refresh result; a still-valid access token may continue serving,
  while an expired or rejected token requires re-authorization.
- CodeArts credit exhaustion: default 600s exponential backoff
  (600→1200→2400→3600s), explicit 0 keeps parking; at most 4 exhausted accounts
  are probed per request; all-pool exhaustion returns 429 with `Retry-After` /
  `reset_at`.
- Per-account HTTP transport isolation: `transport.Client` adds a 256-slot LRU
  transport pool keyed by UID and normalized proxy (16/6 idle limits per
  account); transport failures drop only the affected account's idle
  connections across WorkBuddy, CodeArts, and Raccoon request paths.
- WorkBuddy / CodeArts `11133` historical tool-call and schema hardening: drop
  historical `tool_calls` with truncated JSON arguments and their paired `tool`
  results (preserving legacy `function_call`), translate `\uXXXX`/surrogate
  pairs to RE2 `\x{...}`, and remove patterns RE2 cannot compile.
- WorkBuddy 429/14018 (and 402) balance protection: park paid models until the
  next 04:00 CST while keeping free models serviceable; a positive credit
  refresh lifts the park early. Intl 14017 performs overseas region
  registration and one-time trial claim with a 10-minute cooldown and one retry;
  CN never triggers it.
- Raccoon thinking metadata: parse catalog `params.raccoon_thinking`, expose
  `reasoning_efforts` / `reasoning_can_disable` / `reasoning_default_effort`,
  and map `reasoning_effort` / `reasoning` / `thinking` / explicit
  `raccoon_thinking_level` to upstream `raccoon_thinking_level` (`high` maps to
  `level_4` when both `level_4` and `level_5` exist, `max` to `level_5`;
  non-disableable models fall back to their lowest level).

#### Fixed

- Persist `desktop_chat_compat` through `SaveConfig` and the platform settings
  contributor whitelist.
- Use the provider clock for WorkBuddy 14018/402 04:00 CST reset metadata
  instead of wall-clock time.
- Keep CodeArts keepalive rotating short-lived refresh tokens before they expire
  ahead of the access token.

## [2.17.1] - 2026-12-26

### 中文

#### 修复

- 恢复 CodeArts 定时 Token 保活：新增 `codearts-keepalive` 调度任务，国内站与
  CodeArts 国际站都会注册；首次运行后每 30 分钟调用 `TokenManager.Keepalive`，
  受出口 `enabled` 开关控制，跳过停用、手动停用和已移除账号，复用现有签到节奏
  与单飞刷新，避免闲置账号的一次性 refresh token 在每日签到之间过期。
- CodeArts `refresh code has expired` 与 `invalid refresh token` 归类为终态凭证
  错误：账号标记停用并提示需要重新登录，不再显示为正常并持续重试。
- 补充 CodeArts keepalive 任务注册、30 分钟间隔、开关控制及终态错误测试。

### English

#### Fixed

- Restored scheduled CodeArts token keepalive: added the `codearts-keepalive`
  scheduler job for both mainland and international CodeArts stations; after the
  first run it calls `TokenManager.Keepalive` every 30 minutes, is gated by the
  station `enabled` switch, skips disabled, manually disabled, and removed
  accounts, and reuses the existing check-in pacing and single-flight refresh so
  idle accounts do not let their one-time refresh token expire between daily
  check-ins.
- CodeArts `refresh code has expired` and `invalid refresh token` errors are now
  classified as terminal credential errors: the account is marked disabled and
  flagged for re-login instead of appearing healthy while retrying.
- Added tests for CodeArts keepalive registration, 30-minute interval, enabled
  switch, and terminal refresh errors.

## [2.17.0] - 2026-12-18

### 中文

#### 新增

- 上游正文响应超时：新增 `upstream.body_timeout_seconds`（默认 300）及
  `body_timeout_by_effort` / `body_timeout_by_model` /
  `body_timeout_by_model_effort` 覆盖表，优先级为模型×思考强度 > 模型 >
  思考强度 > 全局 > 300，支持 `-sg`/`-cn` 后缀与大小写不敏感匹配。流式请求
  使用首包后相邻数据的空闲上限，非流式请求使用响应头后的正文总读取预算；未显式
  配置时流式保持旧 `idle_timeout_seconds` 行为。
- 正文超时两段重试：在正文、推理、工具调用、音频等可见输出出现前超时，先同账号
  同模型重试一次，再换账号同模型重试一次；不触发 6004 模型降级、不冷却账号；
  `[DONE]` 后不再重试或丢弃已完成响应；usage 行标记 `auto_retry`，面板显示
  “上游中断自动重试”徽章。
- WorkBuddy 媒体 reserve 硬下限：派发前按 `缓存余额 - 本次预估 >= reserve`
  判断，正好落在保留线仍放行；reserve 为 0 或余额未知时不拦截，免费模型豁免，
  日额度检查保持在后；修复读取余额快照时的数据竞争。
- 实时积分扣减：新增 `realtime_credit_deduct`（默认开启）及面板开关。完成的
  chat 请求携带正数且有限（≤5000）的 `credit` 时，立即扣减缓存账号余额，
  usage 行写入 `credit_applied` / `credit_source`；支持 WorkBuddy（含跨出口
  回退后的实际账号）与 Raccoon，媒体不重复扣减，CodeArts 保持累计差值；
  Raccoon `ConsumeCredit` 更新余额并影响 reserve/选号；扣减入口幂等且异常不会
  进入请求路径。
- 面板补齐正文超时设置、实时积分扣减开关、自动重试徽章及英文/正體中文翻译。

#### 修复

- 修复正文超时重试对推理内容等可见输出的判定。
- 修复跨出口回退后的实时积分扣减账号归属。
- 修复 `mediaBudget` 余额快照读取的数据竞争。
- 修复 `auto_retry` 标记时机、非流式 `[DONE]` 后重试行为和 i18n 覆盖。

### English

#### Added

- Upstream response-body timeout: add `upstream.body_timeout_seconds` (default
  300) plus `body_timeout_by_effort`, `body_timeout_by_model`, and
  `body_timeout_by_model_effort` overrides with priority model|effort > model >
  effort > global > 300, case-insensitive matching, and `-sg`/`-cn` suffix
  handling. Streaming uses the idle gap between chunks after the first chunk;
  non-streaming uses a total body-read budget after response headers; streaming
  keeps the legacy `idle_timeout_seconds` behavior until explicitly configured.
- Two-stage body-timeout retry: when a timeout occurs before any visible output
  (content, reasoning, tool calls, audio, etc.), retry once on the same
  account/model, then once on another account with the same model; no 6004 model
  fallback and no account cooldown; no retry or discard after `[DONE]`; usage
  rows carry `auto_retry` and the panel shows an auto-retry badge.
- WorkBuddy media reserve hard floor: before dispatch require cached balance
  minus estimated cost to be at least the reserve, while landing exactly on the
  reserve is allowed; reserve 0 or unknown balance is not blocked, free models
  are exempt, and the daily limit check still follows; fixes a data race while
  reading the cached balance snapshot.
- Real-time credit deduction: add `realtime_credit_deduct` (default on) with a
  panel toggle. Completed chat requests with a positive finite `credit`
  (≤5000) immediately deduct the cached account balance, and usage rows write
  `credit_applied` / `credit_source`; supports WorkBuddy (including the actual
  account after cross-exit fallback) and Raccoon, skips media double-deduction,
  and leaves CodeArts on cumulative differences; Raccoon `ConsumeCredit`
  updates the balance used by reserve/selection; the hook is idempotent and
  panic-safe so errors never enter the request path.
- Panel adds body-timeout settings, the real-time credit toggle, the auto-retry
  badge, and English/Traditional Chinese translations.

#### Fixed

- Fixed body-timeout retry detection for reasoning content and other visible
  output.
- Fixed real-time credit attribution after cross-exit fallback.
- Fixed the `mediaBudget` data race when reading the balance snapshot.
- Fixed `auto_retry` marker timing, non-stream post-`[DONE]` retry behavior,
  and i18n coverage.

## [2.16.0] - 2026-12-17

### 中文

#### 新增

- WorkBuddy 国际版每日签到：支持 `POST /accounts/checkin` 的 `realm=intl`
  （省略时保持 `cn`；非法值或 `uid` 区域不匹配返回 400），国际版个人账号通过
  `/v2/billing/meter/daily-checkin` 领取每日签到积分；API Key、企业号和封禁账号
  不参与签到。
- 新增设置项 `intl_checkin`（默认开启，配置损坏时 fail-closed 为关闭），在
  `/settings` 暴露并由 `/settings/save` 严格校验布尔值。
- 批量签到默认跳过今日已签账号，支持 `force: true` 强制重签；批量模式乱序并复用
  `checkinpacing` 在相邻真实上游调用间延时，单账号手动签到保持即时。
- 新增定时任务 `workbuddy-intl-checkin`：按 `schedule.checkin` 时段（默认
  09:00/21:00）独立调度，支持 `checkin_jitter_minutes` 错峰，不受国内版
  `checkin_time` 影响；国际版签到跳过仅国内版可用的 Buddy 加油站状态探测。
- 面板新增「国际版每日签到」区块、一键签到按钮、定时自动签到开关和今日签到状态
  卡片；活动历史与今日活动状态区分国际版签到/国内版签到，并补齐英文与正體中文
  翻译。

#### 修复

- 封禁账号不再显示为可签到，也不会进入批量或手动签到请求。
- 补齐国际版签到批量乱序/延时与封禁账号处理的加固测试。

### English

#### Added

- WorkBuddy International daily check-in: `POST /accounts/checkin` accepts
  `realm=intl` (omitted keeps `cn`; invalid values or a `uid` realm mismatch
  return 400), and Global personal accounts claim daily credits through
  `/v2/billing/meter/daily-checkin`; API-key, enterprise, and banned accounts
  are excluded.
- New `intl_checkin` setting (default on, fail-closed to off on corrupt
  settings), exposed by `/settings` and strictly validated as a boolean by
  `/settings/save`.
- Batch check-in skips accounts already checked in today by default and
  supports `force: true`; batches shuffle accounts and reuse `checkinpacing`
  delays between real upstream calls, while single-account manual actions stay
  immediate.
- New `workbuddy-intl-checkin` scheduler job: runs independently at
  `schedule.checkin` slots (default 09:00/21:00), supports
  `checkin_jitter_minutes`, ignores the domestic `checkin_time` override, and
  skips the CN-only Buddy gas-station status probe.
- Panel adds a Global daily check-in section, one-click check-in button,
  automatic check-in toggle, and today's status card; activity history and
  today's status distinguish Global and China check-ins, with English and
  Traditional Chinese translations.

#### Fixed

- Banned accounts are no longer shown as check-in eligible and are excluded
  from batch and manual check-in requests.
- Added hardening tests for Global check-in batch shuffling/pacing and banned
  account handling.

## [2.15.0] - 2026-12-16

### 中文

#### 新增

- 按模型思考强度 `model_reasoning_efforts`：支持为每个模型配置默认档位和“强制覆盖”
  客户端思考参数，覆盖 WorkBuddy（Chat/Responses/Messages）、CodeArts 与 Raccoon；
  未配置规则时请求体保持不变，模型目录增加档位选择器与强制覆盖复选框。
- 签到平滑：新增 `checkin_delay_min/max`（默认 3–8 秒）与 `checkin_jitter_minutes`
  （默认 0），批量/定时签到与 keepalive 支持账号乱序、随机延时和整点错峰；单账号
  手动操作保持即时。
- WorkBuddy CN 定时签到遇到瞬时错误（429、超时、DNS 临时失败、请求处理中等）
  单次 5–10 秒退避重试；批量 `/accounts/refresh` 支持乱序/延时并按原顺序返回。
- WorkBuddy 持久化 `lastAuthError` / `lastAuthErrorAt`（401 或 refresh token 吊销时
  写入，成功恢复后清除），账号视图暴露诊断信息。
- Raccoon：统一 `@raccoon/office-desktop` 桌面 UA（支持 `WB_RACCOON_USER_AGENT`
  覆盖）；管理接口上游认证失败统一返回 502，避免误退面板登录；选号改为动态调度
  （负载比、零积分沉底、429 防乒乓、按剩余积分加权 RPM），首次 429 模型冷却、
  连续 429 整号指数退避并带抖动。
- WorkBuddy Chat 对无业务码 HTTP 500 不记账号错误/不冷却，换号继续并在 60 秒后
  去重安排一次后台 OAuth 刷新；CodeArts 识别 `81011` 审核拒答并返回终止 403，
  不换号、不冷却。
- 用量：新增 `usage.recent_max_rows`（默认 1000，0 不限）和
  `usage.retention_days` / `usage.retention_max_rows`（默认 0 不裁剪），裁剪前按小时
  聚合写入 `usage.jsonl.pruned.gz` 并原子替换；新增 `GET /usage/retention`、
  `POST /usage/prune`、6 小时后台检查与面板设置/手动裁剪。
- 协议兼容：Legacy `/v1/completions` 支持 `prompt` → `choices[].text`（含流式）；
  Responses 接受 `client_metadata` 与被动 `web_search`/`web_search_preview`；
  Chat/Responses 接受 `store` 布尔与 `prompt_cache_retention` 而不返回 400。
- 静态模型目录移除已下线的 `hy3`/`hy3-x`，补充 `hy4std`、`hy4flash`、
  `hy4flash-free`、`minimax-m4`、`glm-5.4`。

#### 修复

- 修复 WorkBuddy 定时签到 429 响应带 JSON 消息时未触发瞬时重试的问题。
- 修复用量裁剪在账本替换后、rollup 位置更新前进程中断可能丢失历史 rollup 的窗口，
  增加持久化 pending-prune 恢复。
- 修复 WorkBuddy fixed-effort/only-reasoning 模型配置 `none` 时的回退。
- 补齐签到平滑提示与用量保留面板的英文/正體中文翻译。

### English

#### Added

- Per-model reasoning effort rules `model_reasoning_efforts`: configure a default
  level and optional “override client” for each model across WorkBuddy
  (Chat/Responses/Messages), CodeArts, and Raccoon; unconfigured requests remain
  unchanged, and the model catalog adds a level selector and override checkbox.
- Check-in smoothing: `checkin_delay_min/max` (default 3–8s) and
  `checkin_jitter_minutes` (default 0); batch/scheduled check-in and keepalive
  shuffle accounts, sample delays, and apply hourly jitter; single-account
  manual actions stay immediate.
- WorkBuddy CN scheduled check-in retries once after 5–10s on transient errors
  (429, timeout, temporary DNS failure, pending request, etc.); batch
  `/accounts/refresh` shuffles/delays and returns results in original order.
- WorkBuddy persists `lastAuthError` / `lastAuthErrorAt` on 401 or revoked
  refresh failures and clears them on recovery; the account view exposes them.
- Raccoon: unified `@raccoon/office-desktop` desktop UA (overridable via
  `WB_RACCOON_USER_AGENT`); admin auth failures return 502 instead of logging
  out the panel; dynamic account scheduling (load ratio, zero-credit sink, 429
  anti-ping-pong, credit-weighted RPM), model-scoped first 429, and account-level
  exponential backoff with jitter on repeated 429s.
- WorkBuddy Chat treats bare HTTP 500 (no business code) as transient without
  account penalty/cooldown, rotates accounts, and schedules one deduped
  background OAuth refresh after 60s; CodeArts treats `81011` moderation
  rejection as terminal 403 without rotation/cooldown.
- Usage: `usage.recent_max_rows` (default 1000, 0 unlimited) and
  `usage.retention_days` / `usage.retention_max_rows` (default 0 = no pruning);
  pruned rows are aggregated hourly into `usage.jsonl.pruned.gz` before atomic
  ledger replacement; adds `GET /usage/retention`, `POST /usage/prune`, a 6-hour
  background check, and panel settings/manual prune.
- Protocol compatibility: legacy `/v1/completions` supports `prompt` →
  `choices[].text` (including streaming); Responses accepts `client_metadata`
  and passive `web_search`/`web_search_preview`; Chat/Responses accept `store`
  booleans and `prompt_cache_retention` without returning 400.
- Static catalogs remove retired `hy3`/`hy3-x` and add `hy4std`, `hy4flash`,
  `hy4flash-free`, `minimax-m4`, and `glm-5.4`.

#### Fixed

- WorkBuddy scheduled check-in now retries HTTP 429 with a JSON message body.
- Usage pruning recovers the rollup position after an interrupted prune between
  ledger replacement and rollup update, preserving historical rollup data.
- WorkBuddy fixed-effort/only-reasoning models now fall back when `none` is
  configured.
- Completed English/zh-Hant translations for check-in pacing toasts and the
  usage retention panel.

## [2.14.0] - 2026-12-10

### 中文

#### 新增

- Raccoon 对齐上游 v2.5.0：可选生图/改图（`raccoon.media_enabled`，默认关闭）、
  图片模型目录、multipart 编辑、尺寸夹紧与稳定的媒体错误码；新增凭证粘贴导入、
  会话上限/设备绑定/IAM 确认、单飞刷新与密钥脱敏。Raccoon 聊天补齐
  `X-RACCOON-Title`、thinking 模型 temperature 过滤、`min_output_tokens`
  回退和 `max_tokens` 越界单次重试；看板新增媒体开关、媒体 realm、重新登录状态
  和粘贴导入。
- Agentic Search：新增 `web_search_backend=local|agentic`（默认 `local`），
  通过 WorkBuddy `/agenttool/v1/agentic_search` SSE 获取云端检索结果并映射引用；
  支持独立启用、增量解析、single-flight 和面板后端选择。
- WorkBuddy 身份版本更新为桌面 5.11.7 / CLI 2.176.0，新增
  `X-Client-Version` / `X-Client-Platform` / `X-Client-Product`，并保持
  CN/intl、桌面/CLI/VSCode/小程序身份区分。
- MCP 新增只读 `get_credit_balance` / `get_model_remaining`：只读本地快照，
  不访问上游、不写用量、不扣费；多 realm 信用按 provider/realm 分桶返回。
- 用量统计新增 `stats_model_aliases` 聚合别名、CodeArts
  `codearts_pricing_estimate`（默认关闭）和 `/usage/board?realm=` 出口筛选；
  别名只影响聚合，最近请求保留原始模型。
- 跨出口回退链 `realm_fallback_chain`（默认关闭）：支持有序去重、目标目录校验、
  `-1017`/`-9999` 模型翻译、API Key 账号白名单保留；Raccoon 加入候选并新增
  `raccoon_pricing_estimate`。
- 图片格式兼容转换：`image_format_policy=auto`（默认）支持 TIFF/SVG/AVIF/
  HEIC/HEIF/BMP/JP2/ICO/TGA → PNG/JPEG；PNG/JPEG 原样透传，BMP 纯 Go 转换，
  外部转换器可选，失败明确返回 415，不静默透传。
- CodeArts 加固：上游 5xx 原状态透传且只重试一次、不冷却账号；上下文窗口适配
  与输出预留；base64 图片总量 >9.5 MiB 返回 400；流中 `param is invalid`
  返回 429 `UPSTREAM_STREAM_REJECTED`；OAuth state 改为随机 72 位十六进制。
- WorkBuddy 远程目录新增 `catalog_remote_enabled`（默认开启）；关闭后回放归档
  目录并保留 live model ID。settings.json 支持 UTF-8 BOM，解析失败拒绝覆盖并
  暴露 `settings_load_error`，不再回退到默认 `admin`。

#### 修复

- Raccoon 外部回退同时改写 `Model` 与 `Raw["model"]`，避免把 WorkBuddy 模型 ID
  原样发给 Raccoon。
- WorkBuddy pool busy 统一返回 429 `pool_busy` + `Retry-After: 5`；strict
  usage 帧补空 delta choices，纯 usage 壳帧丢弃，错误/元数据帧保留。
- 品牌清洗只作用于 system/developer 消息，用户/助手/工具内容保持不变。
- 单账号 `reserveCreditsOverride`：null 继承、0 不预留、正数自定义；重导入/替换
  账号时保留覆盖值，免费模型豁免不变。
- 用量 rollup 在估价开关或统计别名变化时自动重建；by-account 模型统计同步折叠
  别名，历史数据无需删除。

### English

#### Added

- Raccoon parity with upstream v2.5.0: opt-in image generation/editing
  (`raccoon.media_enabled`, off by default), image model catalog, multipart
  edits, size clamping, and stable media errors; paste credential import,
  session-cap/device-bind/IAM confirmation, single-flight refresh, and secret
  redaction. Chat adds `X-RACCOON-Title`, thinking-model temperature stripping,
  `min_output_tokens` fallback, and one-shot `max_tokens` range retry; the panel
  adds media controls, media realm, re-login state, and paste import.
- Agentic Search: `web_search_backend=local|agentic` (default `local`) calls
  WorkBuddy `/agenttool/v1/agentic_search` SSE and maps citations into the
  existing search result shape, with independent enablement, incremental
  parsing, single-flight, and a panel selector.
- WorkBuddy desktop identity 5.11.7 / CLI 2.176.0 with
  `X-Client-Version` / `X-Client-Platform` / `X-Client-Product`, preserving
  CN/intl, desktop/CLI/VSCode/mini-program distinctions.
- MCP read-only `get_credit_balance` / `get_model_remaining`: local snapshots
  only, no upstream call, usage row, or charge; multi-realm credits are returned
  per provider/realm.
- Usage `stats_model_aliases`, CodeArts `codearts_pricing_estimate` (off by
  default), and `/usage/board?realm=` filtering; aliases affect aggregates only,
  recent rows keep the original model.
- Cross-exit `realm_fallback_chain` (off by default): ordered/deduped targets,
  target catalog gate, `-1017`/`-9999` model translation, API-key allow-list
  preservation, Raccoon as a candidate, and `raccoon_pricing_estimate`.
- Image format conversion: `image_format_policy=auto` (default) supports
  TIFF/SVG/AVIF/HEIC/HEIF/BMP/JP2/ICO/TGA to PNG/JPEG; PNG/JPEG pass through,
  BMP is pure Go, external converters are optional, and failures return 415
  instead of silently forwarding the original format.
- CodeArts hardening: upstream 5xx passthrough with exactly one retry and no
  account cooldown; context-window fitting and output reservation; base64 image
  budget >9.5 MiB returns 400; in-stream `param is invalid` returns 429
  `UPSTREAM_STREAM_REJECTED`; OAuth state is random 72-hex.
- WorkBuddy `catalog_remote_enabled` (default true); disabling replays the
  archived catalog and preserves live model IDs. settings.json accepts UTF-8
  BOM, refuses overwrite after parse failure, exposes `settings_load_error`, and
  no longer falls back to the default `admin`.

#### Fixed

- Raccoon external fallback rewrites both `Model` and `Raw["model"]`, so the
  translated model reaches the wire.
- WorkBuddy pool busy returns 429 `pool_busy` + `Retry-After: 5`; strict usage
  frames carry empty-delta choices, pure usage shells are dropped, and
  error/metadata frames are preserved.
- Brand sanitization is limited to system/developer messages; user, assistant,
  and tool content is unchanged.
- Per-account `reserveCreditsOverride`: null inherits, 0 disables reserve, and
  positive values override; re-import/replace preserves the override, and free
  models remain exempt.
- Usage rollups rebuild when pricing or aliases change; by-account model stats
  fold aliases without deleting historical data.

## [2.13.0] - 2026-12-09

### 中文

#### 新增

- 新增可选的 WorkBuddy 历史重复清洗（`history_repetition_scrub_enabled`，默认关闭）：转发上游前折叠 assistant 历史中的短句重复，保留首份，避免 DeepSeek V4.1 Flash 等模型的循环文本在历史中自我强化；不处理 user/tool 消息、代码块、JSON 和工具调用结构。设置页「历史重复清洗」可开关。

### English

#### Added

- Optional WorkBuddy history repetition scrub
  (`history_repetition_scrub_enabled`, off by default): before forwarding
  upstream, collapse repeated short sentences in assistant history while
  keeping the first copy, so loop text from models such as DeepSeek V4.1 Flash
  cannot self-reinforce through history. User/tool messages, code blocks, JSON,
  and tool-call structures are left untouched. Editable under Settings →
  History repetition scrub.

## [2.12.1] - 2026-12-04

### 中文

#### 修复

- 账号异常通知不再把单次瞬时错误当成“连续错误”：只有冷却中，或连续错误达到 2 次且仍有 `lastError` 时才发送 `account_abnormal`。避免空闲账号一次网络抖动后，每 30 分钟重复通知。
- 账号运行时 `lastError` 增加 10 分钟自动过期：超过失败窗口且未冷却/未停用/未认证失效的瞬时错误会自动清空，不再必须等下一次成功请求或手动“测试”；冷却、自动停用、token 失效等真实状态仍保留。

### English

#### Fixed

- Account-abnormal notifications no longer treat one transient failure as a
  consecutive-error alert. `account_abnormal` now fires only while cooling or
  after at least two consecutive errors with a current `lastError`, preventing
  an idle account from repeating the alert every dedupe window after one
  network blip.
- Runtime `lastError` now expires after the 10-minute failure window for
  accounts that are not cooling, disabled, or auth-terminal. A transient
  network/5xx error no longer requires a later successful request or a manual
  "test" click to clear; real cooling/disabled/token-expired states remain.

## [2.12.0] - 2026-12-01

### 中文

#### 修复

- WorkBuddy 上游返回 `11-128 / unapproved channel`（400/403）时自动做三阶段
  内容抢救（split_system → strip_system → neutral_minimal）：同一账号内重试，
  不消耗换号预算、不冷却账号；成功阶段按 `(realm, model, prompt mode,
  system, tools)` 指纹缓存 30 分钟，命中后再次被拦会立即失效并回退原文。
  `prompt.mode=custom` 不参与。
- 临期积分优先加固：权重改为 `1 + sqrt(窗口秒数/剩余秒数)` × 剩余量对数，
  上限 100；窗口外 10%~20% 线性淡入带；新增 60 秒单账号份额上限
  `expiring_share_cap`（默认 70%，0 = 不限），避免单个临期账号被集中打满；
  `/health` 新增脱敏的 `expiring_priority` 聚合与 `rate_limited_10m` 计数。
- CodeArts 连接层错误（传输失败与 502/503/504 egress）只换号并记录
  `last_error`，不再给账号打冷却或连错计数；一次网络抖动不再冻结整池。
- CodeArts 模型权限类错误（TM.000010051 / 未注册 / 福利未领取）只标记
  该（账号 × 模型）组合，30 分钟 TTL 或成功调用后自动恢复；账号本身
  不再被禁用或冷却，全部账号都被标记时返回可读原因。
- CodeArts 冷却参数可配置：`soft_cooldown_seconds` / `err_cooldown_seconds` /
  `err_threshold` 默认保持 60/600/3；`credit_cooldown_seconds` 与
  `auth_cooldown_seconds` 默认 0（保持积分停泊与认证终止），配置后分别
  改为可恢复的定时冷却与指数退避（上限 `auth_cooldown_max_seconds`）。
  面板两个 CodeArts 设置区均可编辑。

#### 新增

- WorkBuddy 新增可选的模型 6004 逐级降级链：模型撞 6004 配额上限时，按
  手工链或「自动免费优先」换到另一个模型重试，单次请求最多 3 跳、避免环、
  过滤虚拟别名，并遵守 API Key 模型白名单；用量按实际服务模型归因，请求
  模型仍保留在 `requested_model`。设置页「模型 6004 逐级降级」可编辑，默认关闭。
- 新增入站 IP/CIDR 黑名单：`ip_blacklist` 命中后 `/v1` 与 `/mcp` 返回
  403 `ip_blocked`，`/health` 与面板保持豁免；`trusted_proxies` 只有可信
  反代（回环默认可信）的 `X-Real-IP` / `X-Forwarded-For` 会被采信。
  设置页「入站 IP 黑名单」可编辑。
- 新增 Claude 直连兼容（默认关闭）：`claude-opus-*` → `deepseek-v4-pro`，
  `claude-sonnet-*` / `claude-haiku-*` → `deepseek-v4.1-flash`；响应回显真实
  模型 ID，API Key 白名单同时接受别名和真实 ID。可选的推理档位归一化把
  `xhigh` / `ultra` 改成 `max`，仅在模型未声明该档位时生效。设置页
  「Claude 直连兼容」可开关。
- 新增 Key 累计积分额度：`credit_limit` 按 Key 汇总用量流水中的
  `credit`，达到上限后在并发槽之前返回 403 `permission_error`；默认 0
  （不限），用量统计失败时放行。API Key 编辑卡可设置。
- 新增本地图片去水印端点 `POST /v1/images/strip-watermark`（默认关闭）：
  仅接受 PNG，本地裁掉底部纯白留白，不调用上游、不消耗积分；支持
  `data:image/png;base64,...` 或裸 base64，返回裁剪后的 PNG 与尺寸。
  设置页「媒体能力」可开启。
- 新增无状态 MCP 服务端点 `POST /mcp`（默认关闭，`mcp_enabled`）：
  支持 MCP 2025-06-18 的 `initialize` / `ping` / `tools/list` / `tools/call`
  JSON-RPC 子集，提供模型列表、生图、改图、生视频、查视频、PNG 去水印
  六个工具；复用现有媒体/模型链路与 API Key、账号、额度边界，不新建计费。
  设置页「MCP 服务端点」可开关。
- 新增面板全量备份/恢复：`GET /settings/backup` 下载 ZIP（账号、设置、
  API Key、完整用量、通知配置；含明文凭证，仅面板会话可用，临时文件 0600、
  不缓存），`POST /settings/restore` 校验后暂存，重启网关时替换数据并保留
  一份 `backup-previous.zip`；恢复采用替换而非合并。设置页「全量备份 / 恢复」
  可操作。

### English

#### Fixed

- WorkBuddy `11-128 / unapproved channel` rejections (400/403) now run a
  three-stage rescue (split_system → strip_system → neutral_minimal) on the
  same account without consuming failover budget or cooling the account. The
  successful stage is cached for 30 minutes by a
  `(realm, model, prompt mode, system, tools)` fingerprint; a cached stage
  rejected again is invalidated and the original body retried. `custom` prompt
  mode is excluded.
- Expiring-credits priority hardening: the weight is now
  `1 + sqrt(window seconds / remaining seconds)` scaled by log10(remaining),
  capped at 100, with a 10-20% linear fade band just outside the window. A
  rolling 60-second per-account share cap (`expiring_share_cap`, default 70%,
  0 = unlimited) prevents one nearly-expired account from being hammered.
  `/health` exposes a credential-free `expiring_priority` aggregate and a
  `rate_limited_10m` counter.
- CodeArts connection-layer failures (transport errors and egress-marked
  502/503/504) now rotate accounts with only a `last_error` note instead of a
  cooldown or strike; one network blip no longer parks the pool.
- CodeArts model-permission errors (TM.000010051 / not registered / benefit
  not found) now mark only the (account, model) pair with a 30-minute TTL,
  cleared on a successful call; the account itself is no longer disabled or
  cooled, and an all-accounts-marked model returns a readable reason.
- CodeArts cooldown parameters are configurable:
  `soft_cooldown_seconds` / `err_cooldown_seconds` / `err_threshold` keep the
  60/600/3 defaults; `credit_cooldown_seconds` and `auth_cooldown_seconds`
  default to 0 (credit park and terminal auth unchanged), and when configured
  switch to a recoverable timed cooldown and exponential backoff (capped by
  `auth_cooldown_max_seconds`). Editable in both CodeArts settings sections.

#### Added

- WorkBuddy now has an opt-in 6004 model fallback chain: when a model hits the
  upstream 6004 quota cap, retry on another model using a manual chain or
  auto free-first selection, at most 3 hops per request, cycle-safe, filtering
  virtual aliases and respecting the API key model allow-list. Usage is
  attributed to the serving model while `requested_model` keeps the original.
  Editable under Settings → Model 6004 fallback; off by default.
- Inbound IP/CIDR blacklist: matching `ip_blacklist` entries get
  403 `ip_blocked` on `/v1` and `/mcp`, while `/health` and the panel stay
  exempt. `trusted_proxies` controls whose `X-Real-IP` / `X-Forwarded-For`
  is honored (loopback is trusted by default). Editable under Settings →
  Inbound IP blacklist.
- Claude direct compatibility (off by default): `claude-opus-*` maps to
  `deepseek-v4-pro`, while `claude-sonnet-*` / `claude-haiku-*` map to
  `deepseek-v4.1-flash`; responses echo the real model ID and API key
  allow-lists accept either spelling. Optional effort normalization rewrites
  `xhigh` / `ultra` to `max` only when the model does not declare that level.
  Editable under Settings → Claude direct compatibility.
- API keys now support a cumulative credit budget (`credit_limit`): the
  ledger's `credit` field is summed per key and requests are rejected with
  403 `permission_error` before taking a concurrency slot once the budget is
  reached. Zero (the default) means unlimited; usage read failures fail open.
  Editable in the API key card.
- Local image watermark strip endpoint `POST /v1/images/strip-watermark`
  (off by default): PNG only, crops trailing opaque-white rows locally with
  no upstream call and no credit spend. Accepts a
  `data:image/png;base64,...` URL or bare base64 and returns the cropped PNG
  plus dimensions. Editable under Settings → Media.
- Stateless MCP endpoint `POST /mcp` (off by default, `mcp_enabled`):
  supports the MCP 2025-06-18 `initialize` / `ping` / `tools/list` /
  `tools/call` JSON-RPC subset with six tools (model list, generate image,
  edit image, generate video, get video, PNG watermark strip). It reuses the
  existing media/model chain and API-key, account and quota boundaries; no
  second billing path. Editable under Settings → MCP endpoint.
- Panel full backup/restore: `GET /settings/backup` streams a ZIP containing
  accounts, settings, API keys, the full usage ledger and notification config.
  It contains plaintext credentials, is panel-session-only, uses a 0600
  temporary file and no-store/no-cache headers. `POST /settings/restore`
  validates and stages an archive; the gateway applies it on the next start,
  replacing (not merging) data and keeping `backup-previous.zip`. Editable
  under Settings → Full backup / restore.

## [2.11.0] - 2026-12-01

### 中文

#### 修复

- 国际版模型别名默认改为 `auto`：实时 `/v3/config` 存在原版模型时直发原版
  （限免期间不再被强制改写到付费 `-sg` 变体）；原版下架时自动回退 `-sg`。
  `WB_INTL_MODEL_ALIAS=0/1` 仍可强制关闭/开启。
- 实时远端目录（`source=remote`）的 `credits` 成为倍率唯一真相，上游调价
  （含免费/恢复付费）即时同步；本地桌面缓存与内置快照仍保留 #774 的
  `x0.00` 占位价保护。
- 注意：若 `affinity_model_pool_sizes` 按 `intl/deepseek-v4.1-flash-sg` 配置，
  auto 模式解析回原版后该键不再匹配，需改为 `intl/deepseek-v4.1-flash`
  （两种拼写可并存）。

### English

#### Fixed

- The intl model alias now defaults to `auto`: when the live `/v3/config`
  still advertises the base model it is sent verbatim (limited-time free
  periods no longer force the paid `-sg` variant); when the base model is
  delisted it falls back to `-sg`. `WB_INTL_MODEL_ALIAS=0/1` still forces
  off/on.
- Live remote catalog credits (`source=remote`) are now the single source of
  truth for multipliers, so upstream price changes (including free promotions
  and restorations) propagate immediately; local desktop cache and the bundled
  snapshot keep the #774 `x0.00` placeholder protection.
- Note: `affinity_model_pool_sizes` keys spelled `intl/deepseek-v4.1-flash-sg`
  stop matching once auto resolves back to the base id; re-key them as
  `intl/deepseek-v4.1-flash` (both spellings can coexist).

## [2.10.5] - 2026-12-01

### 中文

#### 修复

- 通知监控不再把 token 刷新后残留的 `err_count` 当成活跃连续错误；只有
  `last_error` 非空时才会触发 `consecutive_errors` 告警，避免 CodeArts 账号
  每 30 分钟重复提醒。冷却告警逻辑不变。

#### 验证

- `make check`、`make race` 通过。

### English

#### Fixed

- The notification monitor no longer treats a stale `err_count` left after a
  successful token refresh as an active consecutive error; `consecutive_errors`
  only alerts while `last_error` is non-empty, preventing repeated CodeArts
  account-abnormal notifications every 30 minutes. Cooling alerts are unchanged.

#### Verification

- `make check` and `make race` pass.

## [2.10.4] - 2026-12-01

### 中文

#### 修复

- 国际版 WorkBuddy 的限时免费/折扣模型现在会解析 `/v3/config` 的
  `modelPromotions` 并在目录合并后生效；`/v1/models` 会显示真实的 `x0.00`
  免费价，而不是内置快照的旧付费价。
- 过期或禁用的促销不生效；多条促销按优先级取最高；非促销模型仍保留原有的
  x0.00 占位价保护。

#### 验证

- `make check`、`make race` 通过。

### English

#### Fixed

- Active WorkBuddy model promotions from `/v3/config` are now parsed and applied
  after catalog merge, so `/v1/models` shows the real `x0.00` free price instead
  of the stale bundled paid price.
- Expired or disabled promotions are ignored; the highest-priority promotion
  wins; non-promoted models keep the existing x0.00 placeholder protection.

#### Verification

- `make check` and `make race` pass.

## [2.10.3] - 2026-11-30

### 中文

#### 改进

- 通知文本改成卡片式排版：标题、事件/级别、正文、节点/时间之间增加分隔线，
  用量汇总改为多行字段，Telegram、PushPlus 和邮件正文更易读。
- 用量汇总的 Tokens 使用紧凑单位：中文 `万/亿`，繁体 `萬/億`，英文 `K/M/B`。

#### 验证

- `make check`、`make race` 通过；dashboard JS 22/22。

### English

#### Improved

- Notification text now uses a card-style layout with separators between the
  title, event/severity, body and node/time. Usage summaries are rendered as
  multi-line fields for easier reading in Telegram, PushPlus and email.
- Usage-summary Tokens now use compact units: Chinese `万/亿`, Traditional
  Chinese `萬/億`, and English `K/M/B`.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 22/22.

## [2.10.2] - 2026-11-29

### 中文

#### 新增

- 通知标题、正文、邮件主题和测试消息现在跟随面板实例默认语言（中文 /
  繁體中文 / English）；Webhook 的 `event`、`severity` 和 `data` 字段名保持
  英文兼容。
- 补齐「繁體中文」通知文案：账号、积分、任务、请求错误率和用量汇总的标题与
  正文均使用繁体中文，不再简繁混排。

#### 验证

- `make check`、`make race` 通过；dashboard JS 22/22。

### English

#### Added

- Notification titles, bodies, email subjects and test messages now follow the
  instance default panel language (Chinese / Traditional Chinese / English);
  the webhook `event`, `severity` and `data` field names remain English for
  compatibility.
- Completed the Traditional Chinese notification copy for account, credit, job,
  request-error and usage-summary titles and bodies; no mixed scripts.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 22/22.

## [2.10.1] - 2026-11-29

### 中文

#### 修复

- 修复「通知」这类只有一个可见区块的设置分组点击后整页内容消失的问题；单区块
  设置页现在保持 `.page-nav-body` 可见。

#### 验证

- `make check`、`make race` 通过；dashboard JS 22/22。

### English

#### Fixed

- Fixed settings groups with only one visible section (such as Notifications)
  collapsing the whole settings page; single-section settings pages now keep
  the `.page-nav-body` visible.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 22/22.

## [2.10.0] - 2026-11-29

### 中文

#### 新增

- 新增通知中心：支持 Telegram、邮件、通用 Webhook 和 PushPlus 四个渠道，
  可分别启用，并支持单渠道与全部渠道测试发送；所有启用的渠道都会收到所有已启用的事件。
- 支持账号掉线/需要重新登录、定时任务失败、积分/额度快耗尽、网关请求大量失败、
  CodeArts / WorkBuddy 账号异常，以及每日/每周/每月用量汇总；事件开关、阈值、
  去重时间和汇总时间均可在设置页调整。
- 设置页新增「通知」分组（位于「自动化」和「稳定性」之间），包含总开关、
  节点名、渠道卡片、事件与阈值、汇总时间和最近发送结果。
- 通知配置保存到 `accounts/notifications.json`（0600）；面板只返回掩码和
  「已设置」状态，敏感输入留空表示保持原值，勾选清除才会删除。

#### 验证

- `make check`、`make race` 通过；dashboard JS 22/22。

### English

#### Added

- Added the notification center with four channels — Telegram, email, generic
  webhook and PushPlus — each independently enabled, with per-channel and
  all-channel test sends; every enabled channel receives every enabled event.
- Added events for account offline / re-login, scheduled job failures, low
  credits / quota, high gateway request failure rates, CodeArts / WorkBuddy
  account abnormalities, plus daily, weekly and monthly usage summaries.
  Event switches, thresholds, dedupe windows and summary times are configurable
  on the settings page.
- Added a Notifications settings group between Automation and Stability with the
  master switch, node name, channel cards, events and thresholds, summary
  schedules and recent delivery results.
- Notification configuration is stored in `accounts/notifications.json` (0600).
  The panel only returns masked values and set/not-set flags; blank secret
  inputs keep the existing value and an explicit clear removes it.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 22/22.

## [2.9.3] - 2026-11-27

### 中文

#### 新增

- 控制台新增内置品牌图标（负形 M）：`site_icon` 为空时用于浏览器标签和侧栏，
  设置里的自定义图标仍然优先。
- 新增公开的 `/favicon.svg` 和 `/favicon.ico`，不再返回 404。

#### 验证

- `make check`、`make race` 通过；dashboard JS 21/21。

### English

#### Added

- Added the built-in negative-space M brand icon: it is used for the browser tab
  and sidebar when `site_icon` is empty, while a custom icon still wins.
- Added public `/favicon.svg` and `/favicon.ico` endpoints instead of 404s.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 21/21.

## [2.9.2] - 2026-11-26

### 中文

#### 修复

- 设置页的「前缀缓存调度」现在归入「稳定性」分组，和「更稳的会话粘滞键」放在
  一起；此前分组映射没有收录它，会落到「系统」分组。
- 稳定性分组说明补充前缀缓存。

#### 验证

- `make check`、`make race` 通过；dashboard JS 20/20。

### English

#### Fixed

- The "prefix cache routing" settings section now belongs to the Stability group
  next to the sticky-key control; the group map previously missed it and it fell
  back to System.
- The Stability group description now mentions prefix caching.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 20/20.

## [2.9.1] - 2026-11-26

### 中文

#### 修复

- 设置页的「CodeArts 国际接入」区块现在归入「提供商」分组；此前面板分组匹配
  不到它，会把它落到「系统」分组，点「提供商」时看不到。
- 提供商分组说明补充 CodeArts 国际。

#### 验证

- `make check`、`make race` 全部通过；dashboard JS 20/20。

### English

#### Fixed

- The "CodeArts international" settings section now appears under the Providers
  group. The panel group matcher previously fell back to System, so the section
  was missing when Providers was selected.
- The Providers group description now names CodeArts international.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 20/20.

## [2.9.0] - 2026-11-25

### 中文

#### 新增

- 新增 CodeArts 国际站（`codearts-intl`）作为独立 Provider：独立设置、账号目录、
  OAuth（`site=intl`）、Agent session JSON 导入、DPoP 刷新和 Token 额度显示；
  国际站与国内站的凭证、账号和计费相互隔离。国内站的设置与聊天行为不变。
- 国际站请求对齐 CodeArts Agent 26.11.300 的应用层与 TLS 指纹：聊天 header 和
  签名子集、`user_prompt`、独立 uTLS ClientHello（无 ALPN、HTTP/1.1）。
- 面板新增国际站网关卡、账号页、独立设置区和按 realm 的 OAuth/会话导入；
  国际站不提供签到、成长任务和福利积分。
- `codearts-intl` 已加入 `/realm`、设置保存和 API Key 绑定；裸模型在两个
  CodeArts 站同时可用时要求显式 `realm/model`。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 20/20。

### English

#### Added

- Adds the CodeArts international station (`codearts-intl`) as a separate
  provider with its own settings, account folder, OAuth (`site=intl`), Agent
  session JSON import, DPoP refresh, and token quota display. Credentials,
  accounts, and billing are isolated from the mainland station, whose settings
  and chat behavior are unchanged.
- International requests follow the CodeArts Agent 26.11.300 application and TLS
  fingerprint: chat header/signature subset, `user_prompt`, and a separate uTLS
  ClientHello (no ALPN, HTTP/1.1).
- The panel adds the international gateway card, account tab, settings section,
  and realm-aware OAuth/session import. The international station has no
  check-in, growth tasks, or benefit credits.
- `codearts-intl` is accepted by `/realm`, settings saves, and API-key bindings;
  bare models available on both CodeArts stations require an explicit
  `realm/model`.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 20/20.

## [2.8.21] - 2026-11-24

### 中文

#### 修复

- 每日签到只在配置时间跑一次，且批次成功后会清空重试，导致当时处于自动禁用、
  晚加载或晚恢复的账号整天不再签到。现在每日首签后每个时钟小时补扫一次，只处理
  当天还没有成功签到记录的账号；已签账号本地跳过，不再请求上游。
- CodeArts / WorkBuddy 的自动禁用或凭证过期账号在补扫时会先刷新令牌，刷新成功
  可解除自动禁用并完成签到；手动禁用、已删除、封禁和关闭任务的账号仍跳过。
- 失败继续沿用 `checkin_retry_minutes`（默认 30，最大 120）；设为 0 会取消已排队
  的重试并关闭小时补扫。小浣熊保持原有 4 小时窗口。

#### 验证

- `make check`、`make race` 全量通过。

### English

#### Fixed

- The daily check-in ran only once at the configured time and cleared retries
  after a successful batch, so accounts that were auto-disabled, loaded late,
  or recovered later could miss check-in for the whole day. After the daily
  slot, each provider now sweeps once per clock hour and only processes
  accounts without a successful check-in stamped for the local day;
  already-checked accounts are skipped locally without an upstream request.
- Auto-disabled or token-expired CodeArts and WorkBuddy accounts refresh their
  token during the sweep; a successful refresh can clear the auto-disable and
  complete check-in. Manually disabled, removed, banned, and task-disabled
  accounts remain skipped.
- Failures keep the existing `checkin_retry_minutes` backoff (default 30, max
  120); setting it to 0 cancels queued retries and the hourly sweep. Raccoon
  keeps its existing four-hour window.

#### Verification

- `make check` and `make race` pass.

## [2.8.20] - 2026-11-24

### 中文

#### 变更

- 设置页此前「只保存不生效」的运行时开关完成接线：
  - `filter_models_by_key`：`/v1/models` 按 API Key 的模型白名单过滤；
    Chat / Messages / Responses 的白名单仍无条件生效。
  - `reasoning_effort_map`：默认开；WorkBuddy / CodeArts / Raccoon 将不支持的
    思考档位映射到模型目录；关闭时原样透传。
  - `prompt`：支持 `passthrough` / `append` / `custom`，在协议翻译后、调用
    上游前改写一次 system/developer 消息；留空使用内置默认提示词；不实现
    v1 的 403 降级重试。
  - `egress_backoff_enabled`：按代理 URL 记录传输错误与 502/503/504，1 秒起
    翻倍、封顶 15 秒、成功清零；退避出口的账号会被跳过，全部出口都在退避时
    fail-open。
  - `free_model_credit_fallback`：WorkBuddy 免费模型 429 后，同模型优先使用
    付费账号；没有可用付费账号时 fail-open，不替换模型 ID。
- 风控连坐暂停明确标注「当前未支持，配置保留」并禁用控件；v2 继续使用账号级
  和模型级 11140 冷却，不实现 v1 的整区连坐暂停。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 17/17。

### English

#### Changed

- Previously persisted-but-inactive panel settings are now wired into runtime:
  - `filter_models_by_key` filters `/v1/models` by the API key's model
    allow-list; Chat / Messages / Responses enforcement remains unconditional.
  - `reasoning_effort_map` (default on) maps unsupported reasoning levels to
    each model catalog for WorkBuddy, CodeArts, and Raccoon; off passes the
    requested value through unchanged.
  - `prompt` supports `passthrough` / `append` / `custom`, rewriting
    system/developer messages once after protocol translation and before the
    upstream call; blank text uses the built-in default prompt. The v1 403
    degrade/retry path is not implemented.
  - `egress_backoff_enabled` tracks transport errors and 502/503/504 per proxy
    URL, backing off from 1s and doubling to a 15s cap, clearing on success;
    accounts on a backing-off egress are skipped, and selection fails open when
    every egress is backing off.
  - `free_model_credit_fallback` makes WorkBuddy prefer a paid account for the
    same model after a free-model 429 on a free account; it fails open when no
    paid account is usable and never substitutes the model ID.
- The restriction-hold setting is explicitly labeled unsupported and disabled
  while its stored value is retained; v2 keeps account- and model-level 11140
  cooldowns and does not implement the v1 realm-wide hold.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 17/17.

## [2.8.19] - 2026-11-24

### 中文

#### 变更

- 账号代理槽表格改为逐行结构化编辑：协议 / 服务器 / 端口 / 用户名 / 密码，
  密码使用密码框；原始 URL 放在可展开的「高级」行，兼容路径、查询、历史
  `host:port:user:pass` 和特殊凭据。
- 结构化编辑会即时合成并校验 URL，支持 IPv6、省略默认端口、`socks5h` 和
  密码-only 认证；带路径/查询的地址会自动锁定结构化字段并打开原始 URL 编辑。
- 保存和测试前统一校验并拒绝重复地址（路径/查询参与去重）；测试脏行时先保存
  当前槽位列表再探测，避免测到旧地址。
- 保留名称、启用、出口、绑定账号、测试、删除和 Docker `127.0.0.1` 提示；
  不引入浏览器式的网址协议、直连、Proxy DNS 或 SOCKS4。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 17/17。

### English

#### Changed

- Proxy-slot rows are now edited inline as structured fields: protocol, server,
  port, username, and password, with the password masked. The raw URL lives in
  an expandable Advanced row covering paths, queries, legacy
  `host:port:user:pass`, and special credentials.
- Structured edits compose and validate the URL immediately; IPv6, omitted
  default ports, `socks5h`, and password-only auth are supported. URLs with
  paths or queries lock the structured fields and open the raw editor.
- Save and test validate all rows and reject duplicate normalized URLs (path
  and query included). Testing a dirty row saves the current slot list before
  probing so it cannot probe a stale address.
- Existing row actions, exit metadata, enabled/bound state, delete, and the
  Docker `127.0.0.1` caveat remain. Browser-style protocol/direct/Proxy DNS/
  SOCKS4 controls are deliberately not added.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 17/17.

## [2.8.18] - 2026-11-23

### 中文

#### 新增

- 账号代理槽补齐真实出口探测：通过 HTTP / HTTPS(CONNECT) / SOCKS5 代理请求
  出口 IP，成功后回填国家、住宅/机房、ISP/ASN，并可用于自动命名。
- 面板新增「添加代理槽」分步表单（协议 / 服务器 / 端口 / 可选 `user:pass`），
  同时保留完整 URL 行作为高级用法；新增 IPv6 括号处理、URL 去重和 Docker
  `127.0.0.1` 仅指容器自身的提示。
- 自动发现 mihomo 端口恢复可用：`WB_PROXY_DISCOVER_HOST` /
  `WB_PROXY_DISCOVER_PORTS`（默认 `cli-proxy-mihomo`、`17901-17910`，支持
  范围或逗号列表，最多 64 个）。
- 探测与地理查询地址可通过 `WB_PROXY_PROBE_URL` / `WB_PROXY_GEO_URL` 覆盖；
  使用说明见 `docs/proxy-slots.md`。

#### 修复

- 生产入口注入 `ProxyProbe` / `ProxyDiscover`，`/proxy/slots/test` 不再返回
  `proxy probe unavailable`，`/proxy/discover` 不再返回空列表。
- 探测/发现失败按槽位或候选返回，不阻止保存和账号绑定；探测错误会剥离代理 URL
  中的用户名密码；geo 查询失败不否定代理连通性，也不清除上次成功的地理信息。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 17/17。

### English

#### Added

- Proxy slots now perform real exit probing through HTTP / HTTPS(CONNECT) /
  SOCKS5 proxies, storing the exit IP plus country, residential/datacenter kind,
  ISP/ASN, and enabling automatic slot naming.
- The panel adds a structured "Add proxy slot" form (protocol / server / port /
  optional `user:pass`) while keeping the full-URL row for advanced use, with
  IPv6 bracket handling, URL de-duplication, and a Docker `127.0.0.1` caveat.
- Mihomo port discovery works again via `WB_PROXY_DISCOVER_HOST` /
  `WB_PROXY_DISCOVER_PORTS` (defaults `cli-proxy-mihomo`, `17901-17910`; ranges
  or comma lists, up to 64 ports).
- Probe and geo endpoints can be overridden with `WB_PROXY_PROBE_URL` /
  `WB_PROXY_GEO_URL`; see `docs/proxy-slots.md`.

#### Fixed

- The production composition now injects `ProxyProbe` / `ProxyDiscover`, so
  `/proxy/slots/test` no longer returns `proxy probe unavailable` and
  `/proxy/discover` no longer returns an empty list.
- Probe/discovery failures are reported per slot or candidate and never block
  saving or account binding. Probe errors strip proxy URL credentials; a failed
  geo lookup does not fail reachability or erase the last successful geo data.

#### Verification

- `make check` and `make race` pass; dashboard JS suites 17/17.

## [2.8.17] - 2026-11-23

### 中文

#### 变更

- 长会话调度改为可选策略：新增全局 `affinity_long_strategy`，默认 `cohort`
  保持 v2.8.16 的固定账号数轮转，可切换为 `partition` 启用 V1 的 UID 排序
  取模分区。
- 新增 `affinity_provider_strategies` 和 `affinity_provider_page_sizes`，可按
  WorkBuddy / CodeArts / 小浣熊分别覆盖策略和数量；留空或 `-1` 跟随全局，
  `affinity_page_size` 的含义随解析后的策略变化（账号数或分区数）。
- `partition` 模式保留 V1 的共享页游标、区内优先级、分区数覆盖整个 realm 时
  的小池粘滞，以及组外合法回退；`page_size=0` 释放长会话派生键，`1` 保持粘滞。
- 模型设置面板新增策略选择、按提供商覆盖和账号数/分区数动态说明；嵌入
  dashboard 摘要同步更新。

#### 验证

- `make check`、`make race` 全量通过。

### English

#### Changed

- Long-conversation routing is now selectable through the global
  `affinity_long_strategy`: the default `cohort` keeps the v2.8.16 fixed-account
  rotation, while `partition` enables V1 UID-sorted rank-modulo partitions.
- New `affinity_provider_strategies` and `affinity_provider_page_sizes` overrides
  apply per WorkBuddy, CodeArts, or Raccoon; empty or `-1` inherits the global
  setting, and `affinity_page_size` means an account count or a partition count
  depending on the resolved strategy.
- Partition mode preserves V1 shared page cursors, in-page priorities, the
  small-realm sticky guard when partitions cover the whole realm, and safe
  group-external fallback; `page_size=0` drops the long derived key and `1`
  stays sticky.
- Models settings expose the strategy selector, provider overrides, and dynamic
  account-vs-partition labels; the embedded dashboard digest is synchronized.

#### Verification

- `make check` and `make race` pass.

## [2.8.16] - 2026-11-23

### 中文

#### 变更

- 客户端没有显式会话 ID 时，WorkBuddy / CodeArts / 小浣熊现在按「前置
  system/developer + 首条 user」派生前缀亲和，覆盖 Chat、Responses 和
  Messages；开启稳定键后再纳入首条 assistant。显式会话 ID 始终优先。
- 超过 400 条消息的派生会话默认在最多 3 个账号内轮转；新增可选
  `affinity_model_pool_sizes`，按 `realm/model` 收窄低流量模型的新会话账号组。
  账号授权、模型/套餐过滤、并发限额、11140 与安全换号规则均未放松。
- 模型设置新增前缀缓存调度控件（开关、阈值、账号组、cohort JSON）；
  「剩余用量优先」标注为当前未支持并禁用控件，原配置保留。
- usage 行新增 `affinity_mode`、`n_msgs`、`prefix_sha`、`affinity_pool_size`、
  `affinity_fallback` 诊断字段，不记录 prompt 或原始会话 ID。缓存命中仍取决于
  上游行为，本次不承诺命中率。

#### 验证

- `make check`、`make race` 全量通过。

### English

#### Changed

- When a client supplies no explicit session ID, WorkBuddy, CodeArts, and
  Raccoon now derive prefix affinity from leading system/developer messages
  plus the first user message across Chat, Responses, and Messages; stable-key
  mode also includes the first assistant reply. Explicit session IDs still win.
- Derived conversations above 400 messages rotate within at most 3 accounts.
  Optional `affinity_model_pool_sizes` narrows new conversations for low-traffic
  models per `realm/model`. Authorization, model/tier filtering, concurrency
  limits, 11140, and safe failover are unchanged.
- Models settings expose the new prefix-routing controls (enable, threshold,
  account count, cohort JSON). "Remaining usage priority" is labeled unsupported
  and disabled while its stored value is retained.
- Usage rows add `affinity_mode`, `n_msgs`, `prefix_sha`, `affinity_pool_size`,
  and `affinity_fallback`; prompt text and raw session identifiers are never
  logged. Cache reuse still depends on upstream behavior; no hit-rate guarantee.

#### Verification

- `make check` and `make race` pass.

## [2.8.15] - 2026-11-23

### 中文

#### 修复

- CodeArts / Raccoon 的缓存命中 token 现在会从嵌套 usage 字段
  `prompt_tokens_details.cached_tokens` 以及若干旧别名读取；此前看板的缓存命中
  率显示为 0%，实际上游返回的是 95%–99%。历史用量记录不会回补，本修复只对
  新请求生效。

#### 验证

- `make check`、`make race` 全量通过。

### English

#### Fixed

- CodeArts / Raccoon cached-token counts are now read from the nested usage
  field `prompt_tokens_details.cached_tokens` and legacy aliases. The dashboard
  previously showed 0% cache hits while upstreams reported 95%–99%. Historical
  usage rows are not backfilled; the fix applies to new requests.

#### Verification

- `make check` and `make race` pass.

## [2.8.14] - 2026-11-23

### 中文

#### 变更

- 「任务与福利 → 提供商调度」的 WorkBuddy / CodeArts / 豆包卡片新增
  「失败重试（分钟）」：默认 30，范围 0–120，0 表示关闭当日自动重试；
  仍只重试失败账号，截止当天结束。

#### 修复

- `/v1/responses` 的扁平 function tools 与 `tool_choice` 现在转换为 Chat
  Completions 的嵌套形状，修复小浣熊等严格上游返回
  `tools[0].function.name is invalid or missing` 的 400；已是嵌套形状的声明
  保持不变。

#### 验证

- `make check`、`make race` 全量通过。

### English

#### Changed

- The WorkBuddy, CodeArts, and Doubao scheduling cards now expose a
  "retry failed check-in every N minutes" setting: default 30, range 0–120,
  with 0 disabling same-day retries. Only failed accounts are retried, and
  retries still stop at local midnight.

#### Fixed

- `/v1/responses` now converts flat function tools and `tool_choice` into the
  nested Chat Completions shape, fixing strict upstreams such as Raccoon
  rejecting requests with `tools[0].function.name is invalid or missing`;
  already-nested declarations pass through unchanged.

#### Verification

- `make check` and `make race` pass.

## [2.8.13] - 2026-11-22

### 中文

#### 变更

- WorkBuddy CLI 身份对齐官方 CodeBuddy `2.185.0`：CLI/SDK/Node 版本、新增
  `X-Agent-Core` / `X-Feature-Module` 头和 `extra_vars` 字段；账号 UUIDv7 形状
  不变。
- 「任务与福利 → 提供商调度」支持每个 Provider 独立设置每日签到时间：
  WorkBuddy / CodeArts / Raccoon；CodeArts 留空时跟随 WorkBuddy 时间，Raccoon
  留空时保持每 4 小时窗口随机分钟。
- WorkBuddy / CodeArts / 豆包当日签到失败后每 30 分钟重试，直到当天结束；
  已成功的账号不会重复签到。

#### 验证

- `make check`、`make race` 全量通过。

### English

#### Changed

- WorkBuddy CLI identity now matches official CodeBuddy `2.185.0`: CLI/SDK/
  Node versions, new `X-Agent-Core` / `X-Feature-Module` headers and
  `extra_vars` fields; account UUIDv7 shapes are unchanged.
- Provider scheduling now supports independent daily check-in times for
  WorkBuddy, CodeArts, and Raccoon; blank CodeArts follows WorkBuddy, and blank
  Raccoon keeps the random minute in each 4-hour window.
- WorkBuddy, CodeArts, and Doubao retry a failed same-day check-in every 30
  minutes until local midnight; already-successful accounts are skipped.

#### Verification

- `make check` and `make race` pass.

## [2.8.12] - 2026-11-20

### 中文

#### 修复

- CodeArts 账号的签到状态按当前日期判断：昨天的成功记录不再显示为「已签到」，
  跨天但未签到时显示「今日未签到」及上次尝试时间。
- CodeArts 现在应用面板的共享账号限额：保留积分、每日 token / 积分、模型每日
  token 限制会在选号时拦截账号；福利模型和零倍率模型不受每日积分限制。账号
  视图新增 `guard` 状态，超限账号计入 `limited` 而非 `healthy`。

#### 验证

- `make check`、`make race` 全量通过。

### English

#### Fixed

- CodeArts check-in status is now date-aware: yesterday's success no longer
  shows as checked in; before today's run the row shows "not checked in today"
  with the last attempt time.
- CodeArts now applies the panel's shared account limits (reserve credits,
  daily tokens/credits, per-model daily tokens) during account selection;
  benefit and zero-multiplier models stay exempt from the daily credit limit.
  Account views expose `guard`, and limited accounts count toward `limited`
  rather than `healthy`.

#### Verification

- `make check` and `make race` pass.

## [2.8.11] - 2026-11-19

### 中文

#### 修复

- `/v1/models` 现在遵守 `models_only_available` 设置：关闭时返回完整目录；
  开启时，没有可用账号的 realm 不返回模型，PRO/standard 限定模型只在有
  付费账号时出现。覆盖具体 realm、`realm=all` 与 `realm=gateway`。
- 模型可用性判断只看账号是否启用、有凭证且可登录，不把临时冷却或限额算进去，
  避免自动发现客户端反复刷新目录。

#### 验证

- `make check`、`make race` 全量通过。

### English

#### Fixed

- `/v1/models` now honors `models_only_available`: the full catalogue is
  returned when off; when on, a realm with no usable account advertises no
  models and PRO/standard-gated models require a paid account. Applies to
  concrete realms, `realm=all`, and `realm=gateway`.
- Availability checks use enabled, credential-bearing, non-terminal accounts
  only, ignoring transient cooldowns and quotas so auto-discovering clients do
  not churn.

#### Verification

- `make check` and `make race` pass.

## [2.8.10] - 2026-11-18

### 中文

#### 新增

- WorkBuddy 国际版 / 国内版增加后台积分刷新：每 30 分钟刷新一个最久未更新
  的启用账号，周期由 `credits_refresh_hours` 控制（默认 12 小时，0 关闭）。
  失败账号暂停 6 小时并跳过，不会阻塞其它过期账号。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 15/15。

### English

#### Added

- WorkBuddy International and CN now refresh stale credits in the background:
  every 30 minutes one enabled account with the oldest balance is refreshed.
  The TTL is controlled by `credits_refresh_hours` (default 12 hours; 0
  disables). Failed accounts are parked for six hours and skipped so one broken
  account cannot block the rest of the queue.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass (15/15).

## [2.8.9] - 2026-11-18

### 中文

#### 修复

- WorkBuddy 账号列表取消内层纵向滚动，只保留页面纵向滚动；表格横向滚动
  仍然可用，其它设置区块的窗口限高行为保持不变。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 15/15。

### English

#### Fixed

- The WorkBuddy account list no longer creates a nested vertical scrollbar; the
  page remains the only vertical scroller, while horizontal table scrolling is
  preserved and other capped sections are unchanged.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass (15/15).

## [2.8.8] - 2026-11-17

### 中文

#### 修复

- 桌面端账号列加宽到 180px，账号昵称、备注/分组/任务徽章、OAuth、过期时间
  和设备信息允许换行显示，不再被省略号截断；其它数据列和操作列保持不变，
  `<1440px` 继续使用卡片布局。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 15/15。

### English

#### Fixed

- The desktop account column is now 180px wide, and account names, note/group/
  task badges, OAuth, expiry, and device details wrap instead of being clipped
  with ellipses. Other data and action columns are unchanged; `<1440px` keeps
  the card layout.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass (15/15).

## [2.8.7] - 2026-11-16

### 中文

#### 修复

- WorkBuddy 网页活跃补齐 v1 的 300 条内置提示词池；设置页的提示词选择器
  现在可用，开启随机提示词后从自定义列表或全部内置提示词中抽取，关闭时仍
  只发送 `Hi`。
- 发布流程改为只把当前版本的 CHANGELOG 段落写入 GitHub Release，不再把整份
  变更记录附到每个版本；`v2.8.6` 的历史 release notes 也已修正。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 15/15。

### English

#### Fixed

- WorkBuddy web activity now has the full 300-prompt built-in pool from v1.
  The settings prompt picker works again: random-prompt mode draws from the
  custom selection or all built-ins, while the switch-off default remains `Hi`.
- Release publishing now writes only the current version's CHANGELOG section to
  GitHub Releases instead of attaching the whole changelog to every version;
  the historical v2.8.6 release notes were corrected as well.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass (15/15).

## [2.8.6] - 2026-11-16

### 中文

#### 修复

- 账号列表在手机和平板宽度下改为完整卡片布局：原表格只在 ≤640px 切卡片，
  820px 等常见视口仍渲染 1076px 表格，导致积分、请求、总 token、缓存和操作
  列被裁切。现在 <1440px 全部显示卡片，账号徽章可换行；总 token/缓存按顺序
  显示，操作按钮和删除按钮完整可见。1440px+ 继续使用桌面表格。

#### 验证

- `make check`、`make race` 通过；国内版/国际版在 1440、1400、1280、820、
  390px 视口实测无横向溢出。

### English

#### Fixed

- Account lists now use a complete card layout on phones and tablets. The old
  table only switched to cards at ≤640px, so common 820px viewports still
  rendered the 1076px desktop table and clipped credits, requests, total tokens,
  cache, and actions. Below 1440px every field is shown in a card, account
  badges can wrap, total tokens/cache keep their order, and action/delete
  buttons remain fully visible. 1440px+ keeps the desktop table.

#### Verification

- `make check` and `make race` pass; CN/INTL layouts were checked at 1440,
  1400, 1280, 820, and 390px with no horizontal overflow.

## [2.8.5] - 2026-11-16

### 中文

#### 修复

- 重新分配桌面端账号表列宽：1440 宽下所有数据列完整可见，操作列不再遮挡
  出口、权重、积分、请求、总 token 和缓存列；641–1399 宽需要横向滚动时取消
  操作列 sticky，避免盖住右侧数据。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 15/15。

### English

#### Fixed

- Rebalanced the desktop account-table columns so all data columns are visible at
  1440px and the action column no longer covers outlet, weight, credits,
  requests, total tokens, or cache. Between 641 and 1399px the action column is
  no longer sticky, so horizontal scrolling does not hide right-hand data.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass (15/15).

## [2.8.4] - 2026-11-16

### 中文

#### 变更

- 提供商调度开关集中到「自动化」页：WorkBuddy 定时自动打卡、CodeArts 每天
  自动签到、小浣熊每日活跃、豆包自动签到；未启用提供商的卡片自动隐藏，提供
  商设置只保留连接、并发和超时参数。
- 账号列表操作列加宽，避免「删除」等按钮被表格右边缘裁切。

#### 修复

- WorkBuddy 国际版账号现在会执行 `/v2/report` 活动上报，补上国际版每日积分
  的调度路径；不会自动替用户打开账号任务开关。
- Raccoon 每日活跃改为每 4 小时窗口随机分钟尝试一次，失败等下一个窗口重试，
  当日奖励到账后停止触发。
- CodeArts 门户浏览器回调现在按 `secret` → 顶层 `ticket_id` → `state` →
  `redirect` 内嵌 `ticket_id` 做精确匹配；陌生 `secret` 不再阻断
  `ticket_id`/`state` 匹配。

#### 安全边界

- 没有识别出会话标识的回调仍然拒绝；不会自动选中唯一的 pending 会话。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 15/15。

### English

#### Changed

- Provider schedule switches now live on the Automation page: WorkBuddy timed
  activity, CodeArts daily check-in, Raccoon daily activity, and Doubao
  check-in. Cards for disabled providers are hidden; provider settings keep
  only connection, concurrency, and timeout controls.
- The account action column is wider so trailing actions such as Delete are not
  clipped by the table edge.

#### Fixed

- WorkBuddy international accounts now run the `/v2/report` activity job,
  restoring the international daily-credit scheduling path. This does not
  enable account task switches on the user's behalf.
- Raccoon daily activity now attempts once per four-hour window at a random
  minute, retries failed windows, and stops after the day's grant lands.
- CodeArts portal browser callbacks now match exactly by `secret` → top-level
  `ticket_id` → `state` → `ticket_id` nested in `redirect`; an unknown `secret`
  no longer blocks `ticket_id`/`state` matching.

#### Safety boundary

- Callbacks with no recognized session identifier are still rejected; the
  gateway does not guess the sole pending session.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass (15/15).

## [2.8.3] - 2026-11-14

### 中文

#### 修复

- Raccoon 每日活跃改为调用 Web 端 `GET /api/web/office/v3/setting_info` 触发
  `daily_grant`；仅在 access token 被拒时刷新并重试。看板文案改为「触发每日
  活跃」，不再声称刷新登录本身会发放奖励。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 15/15。

### English

#### Fixed

- Raccoon daily activity now triggers `daily_grant` through the authenticated
  web `GET /api/web/office/v3/setting_info` startup request; a token refresh is
  only used to repair a rejected session before retrying. Dashboard wording now
  says "trigger daily activity" instead of claiming a token refresh grants it.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass (15/15).

## [2.8.2] - 2026-11-14

### 中文

#### 变更

- 清理文档、测试夹具和更新器默认路径中的历史外部项目署名与链接；更新器默认
  请求目录改为 `/run/mix2api-updater`，已有自定义路径可用
  `WB_UPDATE_REQUEST_DIR` 覆盖。
- `main` 现在是唯一开发分支；v1.6.6 的 Python 代码已归档在 tag/release/历史
  中，不再位于 `main` 文件树。

#### 修复

- Anthropic Messages 的 `thinking.budget_tokens=31999`（Claude Code 的 MAX）
  现在映射为 `max`，不再降成 `high`；24000 以上映射 `xhigh`。
- CodeArts 的 `thinking.effort` 和 `thinking.budget_tokens` 会解析为对应
  `reasoning_effort`，包括 `max`。
- Raccoon 的 `sn-deepseek-v4-1-flash-1017` 模型目录补上
  `reasoning_efforts`（含 `max`），客户端不再只能选到 high。
- Raccoon 流式请求在客户端收到 `[DONE]` 后断开时，网关仍会读取 post-DONE
  的 credit usage 帧并记录扣分；Chat、Messages、Responses 的流式和非流式
  credit 统计现在一致。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 15/15。

### English

#### Changed

- Removed historical external-project attribution and links from documentation,
  test fixtures, and updater defaults. The default request directory is now
  `/run/mix2api-updater`; existing custom paths can use
  `WB_UPDATE_REQUEST_DIR`.
- `main` is now the only development branch; the v1.6.6 Python tree is archived
  at the tag/release/history and no longer in the `main` tree.

#### Fixed

- Anthropic Messages `thinking.budget_tokens=31999` (Claude Code MAX) now
  maps to `max` instead of `high`; budgets at 24000+ map to `xhigh`.
- CodeArts now derives `reasoning_effort` from `thinking.effort` and
  `thinking.budget_tokens`, including `max`.
- The Raccoon `sn-deepseek-v4-1-flash-1017` catalog now advertises
  `reasoning_efforts` including `max`.
- Raccoon streaming requests now drain and record the post-DONE credit usage
  frame even when the client disconnects at `[DONE]`, matching non-streaming
  credit accounting across Chat, Messages, and Responses.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass (15/15).

## [2.8.1] - 2026-11-13

### 中文

#### 修复

- Raccoon 每日活跃改为刷新登录会话触发上游 `daily_grant`，不再发送 `hi`
  对话、不消耗积分；刷新后轮询账单，到账后记录当日结果。刷新失败不会再被
  标记为已刷新，看板状态与账单保持一致。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 15/15。

### English

#### Fixed

- Raccoon daily activity now triggers the upstream `daily_grant` by refreshing
  the login session instead of sending a `hi` chat, so it no longer spends
  points. It polls the bill after the refresh and records the result when the
  grant lands. A failed refresh is no longer marked as refreshed, keeping the
  dashboard state consistent with the bill.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass (15/15).

## [2.8.0] - 2026-11-13

### 中文

#### 新增

- 最近请求支持服务端筛选：账号、模型、API Key、结果；超过扫描上限时返回
  `total_exact=false` / `scanned`，失败行可展开完整错误。
- 单发 `/v1/messages` 支持稳定亲和键：`WB_MSGSTAT_SHARDS` 打开后按
  *(Key, 模型, system, tools)* 固定账号桶，`WB_MSGSTAT_DAILY_SALT` 控制每日盐。
- Key 并发上限改为有界等待：`WB_CHAT_SLOT_WAIT` 默认 30 秒，超时才 429。
- CodeArts 单账号并发满改为有界等待：`CODEARTS_BUSY_WAIT_SECONDS` 默认 10 秒，
  超时返回 429 + retry metadata，不再误报 502。
- 运营活动任务自动化：portal 活动读取/viewed/claim（回读 `claimed_at`）、
  星巴克协作、记者节活动、活动与成长任务解耦、真实技能分享渠道、模板真实
  场景与四事件组；看板新增运营活动面板。
- 计费头宽松兜底：`WB_SANITIZE_LOOSE_BILLING=1` 时删除严格解析认不出但
  明显是计费头的首段元数据，默认关闭。

#### 安全边界

- 运营活动不伪造成功；App/手机端任务只提示手动完成。
- 技能分享只有拿到真实 `share_code` + link 并确认进度后才上报/领奖。
- 模板任务在服务端进度不前进时停止，不重复刷事件。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件通过。

### English

#### Added

- Recent requests now support server-side account / model / API-key / outcome
  filters, `total_exact=false` + `scanned` when the scan cap is hit, and
  expandable failure details.
- One-shot `/v1/messages` gets a stable affinity key via
  `WB_MSGSTAT_SHARDS`, with an optional daily salt controlled by
  `WB_MSGSTAT_DAILY_SALT`.
- Key concurrency limits now wait up to `WB_CHAT_SLOT_WAIT` (default 30s)
  before returning 429.
- CodeArts per-account concurrency waits up to
  `CODEARTS_BUSY_WAIT_SECONDS` (default 10s) and returns 429 with retry metadata
  instead of a misleading 502.
- Operational campaign automation: portal activity read/viewed/claim with
  `claimed_at` verification, Starbucks and Reporter's Day campaigns, activity/
  growth decoupling, real skill-share channels, real template scenes and the
  four-event group, plus a dashboard activity panel.
- Opt-in loose billing-header cleanup via `WB_SANITIZE_LOOSE_BILLING=1`.

#### Safety boundaries

- Campaign actions never fake success; App/mobile-only tasks are reported as
  manual.
- Skill sharing reports/claims only after a real `share_code` + link and
  verified progress.
- Template tasks stop when server progress does not advance.

#### Verification

- `make check` and `make race` pass; dashboard JS suites pass.

## [2.7.0] - 2026-11-13

### 中文

#### 新增

- CodeArts 请求积分结算：CodeArts SSE 只返回 token，不返回逐请求
  `credit`。现在请求前采样账号累计已用积分，响应后强制刷新统计并按差值
  写入 usage；上游显式返回非零 `credit` 时不重复记账，采样失败不影响聊天。
  同一账号的并发请求共享高水位，避免同一段增量被重复结算。
- API Key 新增日 token 限额：`daily_token_limit`，单位 M，`0` 不限。
  超限在占用并发槽位之前返回 `403 permission_error`；`/v1/messages` 使用
  Anthropic 错误信封。看板 Key 编辑器新增输入框和「日限 NM」徽标。
- 工具 schema 关键字纠偏：WorkBuddy / CodeArts 共用
  `providers.HardenSchemaKeywords`，数字/布尔字符串、`enum` / `examples`、
  `description` / `title` / `format` / `pattern`、`additionalProperties` 和
  null 关键字都会在出站前规整，修复上游 `code 11129`。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 14/14 通过。
- 新增 CodeArts 积分 delta/显式 credit/并发高水位/采样失败、Key 日限额
  存储/折叠/API 拒绝，以及两个 provider 的 schema 关键字纠偏测试。

### English

#### Added

- CodeArts per-request credit settlement: CodeArts SSE reports tokens but not
  per-request `credit`. The gateway now samples the account's cumulative used
  credits before a request, force-refreshes statistics afterward, and writes the
  delta to usage. Explicit non-zero upstream credit is not counted twice, and
  sampling failures never block chat. Concurrent requests share a high-water
  mark so the same delta is not settled twice.
- API keys now support a daily token limit (`daily_token_limit`, in millions;
  `0` = unlimited). The limit is enforced before a concurrency slot and returns
  `403 permission_error`; `/v1/messages` uses the Anthropic error envelope. The
  dashboard key editor adds the field and a `daily limit NM` badge.
- Tool-schema keyword coercion: WorkBuddy and CodeArts share
  `providers.HardenSchemaKeywords`, which normalizes numeric/boolean strings,
  `enum` / `examples`, `description` / `title` / `format` / `pattern`,
  `additionalProperties`, and null keywords before sending upstream, fixing
  upstream `code 11129`.

#### Verification

- `make check` and `make race` pass; the dashboard JS harness passes 14/14
  suites.
- Added coverage for CodeArts credit delta/explicit/high-water/failure, key
  daily-limit storage/fold/API rejection, and schema keyword coercion in both
  providers.

## [2.6.3] - 2026-11-13

### 中文

#### 修复

- Key 列表和分析表正确显示“固定 CodeArts 出口”，不再把 `realm=codearts`
  的 Key 误显示为“跟随面板切换”。

### English

#### Fixed

- The key list and analytics table now display “CodeArts” for keys with
  `realm=codearts` instead of falling back to “Follow panel”.

## [2.6.2] - 2026-11-13

### 中文

#### 修复

- CodeArts 面板 OAuth 回调在携带已认证的 `session_id` 时不再强制校验华为
  改写的 `state`，修复添加账号时一直提示“授权状态不匹配”的问题。浏览器
  直接回调（无 `session_id`）仍按 `state`/`ticket_id` 精确匹配。

#### 变更

- 添加 CodeArts 账号时只生成并展示授权链接，不再自动打开浏览器窗口；新增
  「复制授权链接」，中转后的下一步链接也交给用户自己打开。

#### 验证

- `make check`、dashboard 静态/JS 契约测试通过（14/14 套件）。

### English

#### Fixed

- CodeArts panel OAuth callbacks with an authenticated `session_id` no longer
  enforce Huawei's rewritten `state`, fixing the persistent “authorization
  state mismatch” error. Direct browser callbacks without `session_id` still
  require an exact `state`/`ticket_id` match.

#### Changed

- Adding a CodeArts account now only generates and displays the authorization
  link instead of opening a browser window automatically. A Copy link action
  was added, and the follow-up link after a relayed callback is also left for
  the user to open.

#### Verification

- `make check` and the dashboard static/JS contract tests pass (14/14 suites).

## [2.6.1] - 2026-11-13

### 中文

#### 说明

- 豆包 Work 的 README 与设置页说明补充：当前模型上下文为 256K；该出口后续
  仅做维护，不再继续扩展。

#### 验证

- `make check`、dashboard 静态/JS 契约测试通过。

### English

#### Documentation

- Documented in the README and Doubao Work settings that the provider currently
  has a 256K context window and is maintenance-only; no further expansion is
  planned.

#### Verification

- `make check` and the dashboard static/JS contract tests pass.

## [2.6.0] - 2026-11-13

### 中文

#### 新增

- 豆包 Work 新增活动任务奖励领取：`POST /doubao/tasks/claim`，看板对
  `task_status=2` 的已完成任务显示「领取」按钮。
- 任务缓存保留 `task_id` / `instance_task_id` / `recommend_prompts` /
  `campaign_task_data`，领取时按 `campaign_code` 找到对应任务并提交真实
  `campaign/item/reward/claim` 请求。
- 上游 `biz_error` 原样透传，不把不符合领取条件的情况伪装成成功；成功后
  更新本地任务状态并刷新豆包概览。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 13/13 通过。
- 新增豆包任务领取与缓存字段回归测试。

### English

#### Added

- Doubao Work can now claim completed campaign rewards through
  `POST /doubao/tasks/claim`; the dashboard shows a Claim button for tasks with
  `task_status=2`.
- Cached tasks retain `task_id`, `instance_task_id`, `recommend_prompts`, and
  `campaign_task_data`, so claiming can locate the task by `campaign_code` and
  call the real `campaign/item/reward/claim` endpoint.
- Upstream `biz_error` responses are passed through instead of being reported
  as success; a successful claim updates the local task state and refreshes the
  Doubao overview.

#### Verification

- `make check` and `make race` pass; the dashboard JS harness passes 13/13
  suites.
- Added regression coverage for Doubao task claiming and cached task fields.

## [2.5.0] - 2026-11-13

### 中文

#### 新增

- 新增第五个出口「豆包 Work」原生 Go provider：12 个模型，支持
  `realm=doubao` 和规范 ID `doubao/<model>`；包含 cookies/device 导入、账号池、
  会话亲和、并发/冷却、代理槽、SSE 与非流式 Chat、多轮会话和上游错误映射。
- 豆包 Work 接入看板：独立账号表、导入表单、设置分组、健康/概览/目录路由，
  以及 API Key 的 `doubao` 出口绑定。
- 豆包 Work 支持活动详情、积分/任务读取、手动/全部账号签到和可选东八区每日
  签到调度；新增 `POST /doubao/accounts/probe` 保存电脑端 `landing/checkin`
  的 query/UA 并在签到时重放。
- API Key 新增「全部提供商（`gateway`）」绑定：`/v1/models` 不带 realm 时
  默认返回全出口目录，Chat/Responses/Messages 可使用任意出口；裸模型按全出口
  唯一匹配，同名模型返回 400。
- 绑定具体出口的 Key 行为不变；`realm=all` 仍只代表 WorkBuddy `intl/cn`。

#### 说明

- 豆包签到发奖依赖电脑端活动接口。仅有 Web cookie 时，上游会返回
  `710010702`；provider 会明确返回 400 并提示先在豆包电脑版手动签到，不会
  伪造成功或积分。状态、积分和任务读取不受影响。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 13/13 通过。
- 豆包 provider 测试覆盖导入、账号池、并发、流式/非流式、多轮、代理槽、
  签到 probe、积分/任务读取和调度。

### English

#### Added

- Added a fifth exit, Doubao Work, as a native Go provider: 12 models,
  `realm=doubao` and canonical `doubao/<model>` IDs; cookie/device import,
  account pool, session affinity, concurrency/cooling, proxy slots, SSE and
  non-streaming Chat, multi-turn conversations, and upstream error mapping.
- Doubao Work is wired into the dashboard: a dedicated account table, import
  form, settings group, health/overview/catalog routes, and `doubao` API-key
  exit binding.
- Doubao Work supports campaign detail, credits/tasks reads, manual/all-account
  check-in, and an opt-in CST daily check-in job. The new
  `POST /doubao/accounts/probe` stores the desktop `landing/checkin` query/UA
  and replays it for check-in.
- API keys can now be bound to “All providers” (`gateway`): `/v1/models`
  without a realm defaults to the all-exit catalog, and Chat/Responses/Messages
  may use any exit. Bare models must match exactly one exit; a same-named model
  on multiple exits returns 400.
- Keys bound to a concrete exit are unchanged; `realm=all` still means
  WorkBuddy `intl/cn` only.

#### Notes

- Doubao check-in rewards require the desktop activity endpoint. With only a
  web cookie, upstream returns `710010702`; the provider returns a clear 400
  asking the operator to check in from the Doubao desktop client. It does not
  fake success or credits. Status, credits, and task reads still work.

#### Verification

- `make check` and `make race` pass; the dashboard JS harness passes 13/13
  suites.
- Doubao provider tests cover import, pool, concurrency, streaming and
  non-streaming chat, multi-turn conversations, proxy slots, the check-in
  probe, credits/tasks reads, and scheduling.

## [2.4.0] - 2026-11-12

### 中文

#### 新增

- 模型 ID 支持出口限定写法：`intl/<model>`、`cn/<model>`、
  `codearts/<model>`、`raccoon/<model>`。Chat Completions、Responses 和
  Anthropic Messages 会精确路由到对应出口，向上游发送裸模型 ID，并在响应中
  回显出口限定 ID；裸模型 ID 保持兼容。
- 新增 `GET /v1/models?realm=gateway`，汇总所有已注册出口的模型目录，返回
  带 `realm` / `provider` / `upstream_id` / `qualified_id` 的 canonical ID。
  `realm=all` 仍只表示 WorkBuddy `intl` / `cn`。
- API Key 模型白名单同时匹配 canonical ID 和上游裸 ID；Key 绑定出口仍是硬
  策略，出口前缀不能越权。显式 realm 与模型出口冲突时返回明确错误。
- 看板 Key 选择器改为 gateway-first 并按出口过滤；分析矩阵和 Agent 配置
  使用出口限定 ID，避免不同出口同名模型混淆。
- Usage 继续用上游裸 `model` 做计费/定价，同时记录 canonical
  `requested_model`；分析按请求 ID 分组，保留“客户端实际请求的是哪个出口”。
- WorkBuddy 积分包改为分页拉取（200 条/页，最多 10 页），免费包纳入
  `Status:[0,1,2,3]`，并使用官方 `resource-summary` 累计容量作为积分总量。

#### 修复

- 活跃账号超过 200 个积分包时，历史不再被第一页截断。
- 已用完/过期的签到、成长积分包不再从积分获取历史里消失。
- 套餐明细求和低于官方累计值时，积分总量、已用和剩余改为以官方 summary
  为准；summary 没有容量字段时才回退到明细求和。
- 某一页积分请求失败时保留已拉到的数据，不会让整次刷新失败。

#### 验证

- `make check`、`make race` 全量通过；dashboard JS 套件 12/12 通过。
- 新增出口限定模型路由、Key 白名单、Usage 归属、网关目录和积分分页回归测试。

### English

#### Added

- Model IDs now accept exit-qualified forms: `intl/<model>`, `cn/<model>`,
  `codearts/<model>`, and `raccoon/<model>`. Chat Completions, Responses, and
  Anthropic Messages route exactly to that exit, send the bare upstream ID to
  the provider, and echo the canonical qualified ID to clients. Bare model IDs
  remain compatible.
- Added `GET /v1/models?realm=gateway`, an all-exit catalog with `realm`,
  `provider`, `upstream_id`, and `qualified_id` fields on canonical entries.
  `realm=all` still means WorkBuddy `intl` / `cn` only.
- API-key model allow-lists match both canonical and upstream IDs. A key's bound
  realm remains hard policy, so an exit prefix cannot escape it; conflicting
  explicit realms and model exits are rejected clearly.
- The dashboard key picker is gateway-first and realm-filtered; the analytics
  matrix and agent configuration use exit-qualified IDs so same-named models on
  different exits no longer collapse together.
- Usage keeps the bare upstream `model` for billing/pricing and records the
  canonical `requested_model` for analytics, preserving which exit the client
  actually requested.
- WorkBuddy credit packages are fetched across pages (200 per page, up to 10
  pages), free packages include `Status:[0,1,2,3]`, and the official
  `resource-summary` cumulative capacity is preferred for credit totals.

#### Fixed

- Accounts with more than 200 credit packages no longer lose the rest of their
  history after the first page.
- Used or expired check-in/growth packages no longer disappear from the credit
  grants view.
- When package-row totals are lower than the official cumulative value, total,
  used, and remaining credits now follow the official summary; row totals are
  used only when the summary has no capacity fields.
- A failed credit page keeps the rows already fetched instead of failing the
  whole refresh.

#### Verification

- `make check` and `make race` pass; the dashboard JS harness passes 12/12
  suites.
- Added regression coverage for exit-qualified routing, key allow-lists, usage
  attribution, the gateway catalog, and credit package pagination.

## [2.3.2] - 2026-11-12

### 中文

#### 修复

- 国内版 Buddy 加油站徽章不再被更早的定时重试失败覆盖：只要账号当天已有
  `lastCheckin` 成功记录，就显示「已领」；失败记录仍保留在活动历史里供排查。
- 同步更新 dashboard 资产哈希与文件大小元数据，并新增该场景的 dashboard
  JS 回归测试。

#### 验证

- `make check`、`go test -race ./internal/web ./tests/dashboard` 通过；
  dashboard JS 套件 10/10 通过。

### English

#### Fixed

- The China Buddy check-in badge is no longer overwritten by an earlier
  scheduler retry failure. When the account already has a successful
  `lastCheckin` record for today, the badge shows Claimed; failed attempts
  remain in the activity history for diagnosis.
- Updated the dashboard asset hash and size metadata and added a dashboard JS
  regression test for this case.

#### Verification

- `make check` and `go test -race ./internal/web ./tests/dashboard` pass; the
  dashboard JS harness passes 10/10 suites.

## [2.3.1] - 2026-11-12

### 中文

#### 修复

- 未绑定 realm 的 API Key 请求多个 provider 共有的模型时，优先使用持久化的
  活动出口；如果活动出口的模型目录没有该模型，再按原 provider 顺序回退。
  显式 realm 和 API Key 绑定 realm 的优先级不变。修复国内版活动出口下，
  `deepseek-v4.1-flash` 这类同名模型被 CodeArts 抢先路由、usage 记到
  `realm=codearts` 的问题。
- 新增活动出口优先与模型缺失回退的回归测试。

#### 验证

- `go test ./internal/api`、`go test -race ./internal/api` 和 `make check`
  通过。

### English

#### Fixed

- An API key without a bound realm now prefers the persisted active realm when
  several providers expose the same model. If the active realm's catalog does
  not carry the model, resolution falls back to the previous provider order.
  Explicit realm and API-key-bound realm precedence is unchanged. This fixes
  shared models such as `deepseek-v4.1-flash` being routed to CodeArts while
  the active exit was WorkBuddy China, which recorded usage under
  `realm=codearts`.
- Added regression tests for active-realm preference and fallback when the
  model is missing from the active catalog.

#### Verification

- `go test ./internal/api`, `go test -race ./internal/api`, and `make check`
  pass.

## [2.3.0] - 2026-11-12

### 中文

#### 新增

- CodeArts（华为云）接入内置每日自动签到：复用 WorkBuddy 国内版的
  `schedule.checkin` 时段（默认 09:00 / 21:00），每个时段每天最多执行一次；
  进程启动后若已错过最近时段会补跑一次。受设置页「每天自动签到」开关
  （`credits_auto_claim`）和 CodeArts 出口启用状态控制，只处理已启用账号；
  单账号失败会脱敏后汇总上报，不会中断其他账号。
- WorkBuddy 账号视图新增「到期积分」统计：汇总所有未过期、有明确到期日的
  套餐包余额，并单独显示当前临期窗口内的金额和包数；账号行、提供商卡片和
  积分明细都能看到该口径，后端同时通过 `AccountView.expiring` 和
  `credits/detail` 的 `expiring` 字段返回。
- 用量页新增「当前区域 / 全部区域」口径切换：默认跟随当前版本，KPI、Token
  时序、热力图、模型性能、最近请求和用量明细使用同一区域；所有请求显式携带
  `realm`，不再依赖服务端默认值。

#### 界面

- 看板统一为单一的新导航布局，移除「传统布局 / 控制台布局」切换；`/classic`
  仅保留为兼容静态别名，不再切换到旧壳。
- 侧栏导航按「工作台 / 资源 / 系统」分组，入口依次为总览、用量、账号与提供商、
  模型、自动化、媒体、智能体、设置、日志，减少同义页面和重复入口。
- 账号页改成提供商标签视图：WorkBuddy 国际、WorkBuddy 国内、CodeArts、小浣熊
  分开显示各自账号、凭证、积分、出口和操作，不再把不同提供商堆在同一屏。
- 设置页改成左侧分组导航：基础、提供商、模型与定价、路由与限额、自动化、
  稳定性、系统；每次只显示当前模块的设置，提供商接入不再混在通用 API 设置里。
- 用量页恢复控制台版数据看板形态：保留「本页导航」侧栏、区间选择、KPI、
  Token 时序、最近请求、工作回溯和用量明细；移动端收起页内导航，区间选择
  置顶，KPI 保持两列。内容区不再重复显示「数据看板」标题，只保留顶栏标题和
  区间摘要。
- 去掉账号页多余的区块导航和重复标题，统一卡片、表格、工具栏和空状态间距。
- 修复手机端左侧导航遮罩被基础 `display:none` 规则覆盖的问题：菜单打开后
  点击非菜单区域会关闭侧栏。
- 修复左上角菜单图标被按钮默认 padding 压缩成小点的问题：图标按钮改为无
  padding，并使用更清晰的列表/菜单图标。

#### 修复

- 到期积分按查看时间重新计算，而不是沿用上一次积分快照里的 `days_left`；
  已过期、无到期日、企业包、零余额包和无效日期不再计入，统计口径与调度器
  选择临期包的口径一致。
- 积分明细刷新返回空统计时会清掉旧的到期积分，不再残留上一个账号或上一次
  刷新的数字；账号行的颜色改为按窗口内余额占比判断，不再因为最近一个包而
  把全部余额标红。
- 切换区域或区间时，静态区、热力图和最近请求各自带代次保护，慢到的旧响应
  不会覆盖新区域的数据；轮询去重键包含区域，避免国内版和国际版互相挡住请求；
  模型性能折叠区跟随当前区间，不再沿用旧的范围状态。

#### 验证

- `make check`、`make race` 全量通过；仪表盘 JS 套件 9/9 通过，包含新增的
  区域口径和到期积分回归测试。

### English

#### Added

- CodeArts now uses the built-in daily check-in scheduler. It reuses the shared
  `schedule.checkin` slots (09:00 / 21:00 by default), runs at most once per
  slot per day, and catches up once after startup if the latest slot was
  missed. It is gated by the existing daily auto-check-in setting
  (`credits_auto_claim`) and the CodeArts exit, only processes enabled
  accounts, and reports sanitized per-account failures without stopping other
  accounts.
- WorkBuddy account views now report expiring credit totals: all unexpired
  packages with a finite expiry date, plus the amount and package count inside
  the current expiring window. The account row, provider cards, and credits
  detail panel show the same figures; the backend exposes them through
  `AccountView.expiring` and the `expiring` field of `credits/detail`.
- The Usage page now has a Current realm / All realms switch. KPIs, the token
  timeline, heatmap, model performance, recent requests, and usage detail use
  the same scope, and every request sends `realm` explicitly instead of
  relying on the server default.

#### Interface

- The dashboard now uses one navigation layout. The classic/console layout
  switch and its menu entries were removed; `/classic` remains only as a
  byte-compatible alias and no longer switches shells.
- The sidebar is grouped into Workspace, Resources, and System: Overview,
  Usage, Accounts & providers, Models, Automation, Media, Agents, Settings,
  Logs.
- Accounts are provider-scoped tabs: WorkBuddy International, WorkBuddy China,
  CodeArts, and Raccoon show their own accounts, credentials, credits, exits,
  and actions instead of stacking every provider on one screen.
- Settings use a left module rail: Basics, Providers, Models & pricing, Routing
  & limits, Automation, Stability, System. Only the selected module is shown,
  and provider setup is no longer mixed into generic API settings.
- The Usage page restores the console data-dashboard shape: a page-level
  navigation rail, range selector, KPIs, token timeline, recent requests, work
  history, and usage detail; mobile hides the page rail, moves the range
  selector above the KPI grid, and keeps two columns. The content area no longer
  repeats the Data dashboard heading; only the top bar title and range summary
  remain.
- Removed the extra accounts section navigation and duplicate headings, and
  normalized card, table, toolbar, and empty-state spacing.
- Fixed the mobile sidebar backdrop being hidden by the base `display:none`
  rule; tapping outside the open menu now closes it.
- Fixed the top-left menu icon being squeezed into a dot by the button's default
  padding; icon buttons now use zero padding and a clearer list/menu glyph.

#### Fixed

- Expiring credits are recomputed at view time instead of reusing the
  `days_left` value from the last credits snapshot. Expired, no-expiry,
  enterprise, zero-balance, and invalid-date packages are excluded, matching
  the scheduler's expiring-package eligibility.
- A credits-detail refresh that returns no summary now clears the previous
  expiring value instead of leaving the old account's figures on screen. The
  account-row color now reflects the share of credits inside the window rather
  than turning the whole balance red because of the nearest package.
- Static panels, the heatmap, and recent requests use generation guards when
  the realm or range changes, so a slower old response cannot overwrite newer
  data. Poll deduplication keys include the realm, the performance panel
  follows the current range, and switching realms refreshes the static area
  and heatmap.

#### Verification

- `make check` and `make race` pass; the dashboard JS harness passes 9/9 suites,
  including the new realm-scope and expiring-credit regression tests.

## [2.2.0] - 2026-11-12

### 中文

#### 新增

- WorkBuddy 国际版 / 国内版新增可选 uTLS 出站指纹桥：进程内 loopback
  CONNECT bridge 复刻官方 Node/OpenSSL ClientHello（18 个 cipher、10 个
  extension、无 ALPN），JA3 / JA4 与抓包值完全一致。
- 通过 `MIX2API_TLS_FINGERPRINT=node`（兼容 `WB_TLS_FINGERPRINT=node`）启用，
  默认关闭；只影响 WorkBuddy 的 HTTPS 出站，CodeArts / Raccoon 继续使用 Go
  原生 TLS。
- 代理槽支持 HTTP / HTTPS / SOCKS5；bridge 只监听 loopback，使用随机 secret
  认证，并继续校验上游证书。
- 构建工具链升至 Go 1.26，uTLS 升至 1.8.2，并升级 brotli / compress /
  x/net / x/crypto / x/sys；`govulncheck` 复扫为 0 漏洞。

#### 解决的问题

- Go `crypto/tls` 的 ClientHello 与 WorkBuddy 官方客户端不同，HTTP 层即使
  完全一致，仍可能在 TLS 指纹层被区分。
- 原有传输路径没有可切换的 TLS 指纹能力，无法在不改业务代码的情况下验证
  上游对指纹的响应。

#### 结果

- 启用后 WorkBuddy HTTPS 请求使用精确的 Node/OpenSSL ClientHello，HTTP/1.1、
  keep-alive、SSE、代理槽和证书校验行为保持不变。
- 未启用或使用不支持的模式时保持原行为；不支持的代理 scheme 会明确失败，
  不会静默回退。
- 新增 ClientHello JA3/JA4、未认证 CONNECT、直连、HTTP / HTTPS / SOCKS5
  代理、keep-alive、证书失败和真实上游握手测试；全量 `go test ./...` 通过。
- 使用 WorkBuddy 国内版真实账号完成非流式 chat 与 SSE 流式 smoke，均返回
  200；smoke 使用复制数据目录，未修改生产数据。

### English

#### Added

- Add an optional uTLS outbound fingerprint bridge for WorkBuddy International
  and China. The in-process loopback CONNECT bridge reproduces the official
  Node/OpenSSL ClientHello (18 ciphers, 10 extensions, no ALPN), matching the
  captured JA3 / JA4 exactly.
- Enable it with `MIX2API_TLS_FINGERPRINT=node` (`WB_TLS_FINGERPRINT=node` is
  accepted as an alias). It is off by default and only affects WorkBuddy HTTPS
  upstreams; CodeArts and Raccoon keep Go's native TLS.
- Proxy slots support HTTP, HTTPS, and SOCKS5. The bridge listens only on
  loopback, authenticates with a random secret, and still verifies upstream
  certificates.
- The build baseline moves to Go 1.26, uTLS to 1.8.2, and brotli / compress /
  x/net / x/crypto / x/sys to their fixed versions; a fresh `govulncheck` scan
  reports 0 vulnerabilities.

#### Problems fixed

- Go `crypto/tls` presents a different ClientHello from the official WorkBuddy
  client, so matching HTTP headers alone could still be distinguished at the
  TLS fingerprint layer.
- The previous transport had no switchable TLS fingerprint path, making it
  impossible to validate upstream behavior without changing business code.

#### Result

- With the switch enabled, WorkBuddy HTTPS requests use the exact Node/OpenSSL
  ClientHello while HTTP/1.1, keep-alive, SSE, proxy slots, and certificate
  verification stay unchanged.
- The default path is unchanged; unsupported proxy schemes fail explicitly
  instead of silently falling back.
- Added ClientHello JA3/JA4, unauthenticated CONNECT, direct, HTTP / HTTPS /
  SOCKS5 proxy, keep-alive, certificate-failure, and live upstream handshake
  tests; the full `go test ./...` suite passes.
- A real WorkBuddy China account completed both non-streaming chat and SSE
  streaming smoke requests with HTTP 200; the smoke used a copied data
  directory and did not modify production data.

## [2.1.1] - 2026-11-12

### 中文

#### 修复的问题

- 看板切换国际版 / 国内版 / 全部时，usage cache 保存会删除其他 realm 的缓存
  条目，导致每次切换重新全量扫描 `usage.jsonl`；生产/备用端实测切换卡顿约
  6.5–17 秒。
- snapshot / series / analytics 在日志没有新增时仍会每 5 秒重写数 MB 的
  checkpoint，造成持续 CPU 和磁盘 IO。
- 部分模型没有走结构化 `tool_calls`，而是把 DSML / `<run_code>` 工具调用
  打印在正文里；Agent 客户端收不到调用，可能重复追问并让上下文持续变长。
- 带内 SSE `error` 可能被当成正常完成，失败流也可能被恢复成可执行的工具调用。
- CodeArts / Raccoon 的 legacy `functions` 在 allowlist 阶段被丢弃；
  `tool_choice=none` 时工具声明被清空，模型拿不到函数 schema。

#### 修复结果

- cache 按 realm 独立保存，切换视图不再互相清缓存；日志 offset 没有推进时
  不重写 checkpoint。
- Chat Completions 只恢复请求中已声明的打印式工具调用；真实结构化调用优先；
  未闭合、畸形、未声明的调用不恢复。
- 流内错误按失败处理：不补成功 finish，不从失败流中恢复工具调用。
- CodeArts / Raccoon 保留 legacy `functions` 并转换为标准 `tools`，同时保留
  `function_call` / `tool_choice=none` 语义；显式 `tools` 仍优先。

### English

#### Problems fixed

- Saving the usage cache for one realm deleted entries for the other realms, so
  switching between intl / cn / all forced a full `usage.jsonl` rescan
  (observed 6.5-17s stalls on production/backup).
- snapshot / series / analytics rewrote multi-megabyte checkpoints every five
  seconds even when the log had not advanced, causing sustained CPU and disk IO.
- Some models printed DSML / `<run_code>` tool calls in the message body instead
  of emitting structured `tool_calls`; agent clients saw no call and could ask
  again, growing the context.
- An in-band SSE `error` could be treated as a successful completion, and a
  failed stream could still be recovered into executable tool calls.
- CodeArts / Raccoon dropped legacy `functions` during the allowlist stage, and
  `tool_choice=none` cleared the tool declarations so the model received no
  function schema.

#### Result

- Caches are kept per realm, so switching views no longer clears the others;
  unchanged log offsets no longer rewrite checkpoints.
- Chat Completions only recovers printed tool calls declared by the request;
  real structured calls win, and unclosed, malformed or undeclared calls are
  rejected.
- In-band errors fail closed: no successful finish and no recovered calls.
- CodeArts / Raccoon preserve legacy `functions` by converting them to standard
  `tools`, and retain `function_call` / `tool_choice=none` semantics; explicit
  `tools` still take precedence.

## [2.1.0] - 2026-11-11

### 中文

#### 新增

- 设置页新增「品牌外观」：可自定义浏览器标签标题、侧栏品牌名和图标
  （favicon + 侧栏品牌图标），支持 http(s) 图标 URL 或不超过 512KB 的图片
  上传。设置保存在 `settings.json`，只影响看板显示；API、健康检查和更新检查
  里的项目名不变。

### English

#### Added

- Add a Settings → Branding section for the browser tab title, sidebar brand
  name and icon (favicon plus sidebar mark). It accepts an http(s) icon URL or
  an uploaded image up to 512KB. Values live in `settings.json` and affect the
  dashboard only; API, health and update-check project identity stay unchanged.

## [2.0.7] - 2026-11-11

### 中文

#### 性能

- 新增持久化 analytics 聚合表 `usage-rollup.sqlite3`：按天/出口/账号/模型/Key
  聚合请求、错误、Token、积分、成本、TTFT/速度/耗时。现有 analytics 缓存
  失效时优先读表，不再重新解析整份 JSONL；表按日志 offset 增量推进，缺失或
  损坏时安全回退到原扫描。本机 19.5k 行首次建表约 0.64 秒，后续读取约 3 毫秒。

### English

#### Performance

- Add a persistent analytics rollup (`usage-rollup.sqlite3`) keyed by
  day/realm/account/model/key, storing requests, errors, tokens, credits, cost,
  TTFT/speed/elapsed sums and max_at. When the analytics view cache is invalid,
  the rollup answers the query without reparsing the whole JSONL. It advances by
  log offset and safely falls back to the original scan if missing/corrupt. On a
  local 19.5k-row ledger, the first build takes about 0.64s and later reads take
  about 3ms.

## [2.0.6] - 2026-11-11

### 中文

#### 性能

- usage 聚合扫描改用紧凑的 `scanRow` 结构解码，避免每行创建 `json.Decoder`
  和大部分 interface boxing；保留 `Row` map 作为兼容边界。本机 19.5k 行全量
  `/usage` 从约 0.82 秒进一步降到约 0.60 秒。

### English

#### Performance

- Decode aggregation scans through a compact `scanRow` struct instead of a
  per-line `json.Decoder` into `map[string]any`, keeping `Row` as the
  compatibility boundary. A local 19.5k-row full `/usage` scan drops from about
  0.82s to about 0.60s.

## [2.0.5] - 2026-11-11

### 中文

#### 性能

- 修复全量用量扫描的主要 CPU 热点：pricing timeline 不再在每行定价时深拷贝；
  新增单次扫描复用的不可变 `RowPricer`，避免每行 `os.Stat`、锁和重复查表。
  本机 19.5k 行数据上，全量 `/usage` 从约 75.7 秒降到约 0.82 秒。

### English

#### Performance

- Remove the dominant full-scan CPU hotspot: per-row pricing no longer deep-copies
  the entire policy timeline. A per-scan immutable `RowPricer` reuses the
  timeline, policy, markup and override tables instead of statting and locking
  for every row. On a local 19.5k-row ledger, a full `/usage` scan drops from
  about 75.7s to about 0.82s.

## [2.0.4] - 2026-11-11

### 中文

#### 修复

- 修复跨天后用量视图重新全量扫描：analytics 的日对齐窗口在“今天”还没有任何
  用量、日桶尚未生成时，将缺失的当天视为空，不再回退扫描整份日志；迁移后的
  v1 series cache 在开放窗口下允许当前分钟/小时尚未产生桶，同样按空数据处理。

### English

#### Fixed

- Avoid a full usage-log rescan after local midnight: day-aligned analytics
  windows treat the current day's missing bucket as empty, and migrated v1
  series caches serve open windows whose current minute/hour has no rows yet
  instead of falling back to a cold scan.

## [2.0.3] - 2026-11-11

### 中文

#### 修复

- 修复迁移后用量缓存失效：`ValidateCachePosition` 改为按 size/offset/tail
  内容校验，不再依赖原文件 inode/path；v1 全局（`realm: null`）
  analytics/series checkpoint 仅由 all-realm 视图复用，具体 realm 仍走
  对应缓存或按 realm 过滤扫描；日对齐的 analytics 窗口复用 v1 日桶，避免
  重新全量扫描。

### English

#### Fixed

- Usage checkpoints survive a data migration: `ValidateCachePosition` now
  validates the size/offset/tail content instead of the original inode/path.
  v1 global (`realm: null`) analytics/series checkpoints are adopted by the
  all-realm view only; scoped realms still use an exact entry or a
  realm-filtered scan. Day-aligned analytics windows use the v1 per-day buckets
  instead of rescanning the full usage log.

## [2.0.2] - 2026-11-11

### 中文

本次补丁将 v1.6.6 的 Raccoon（商汤小浣熊）每日活跃打卡移植到 v2，并恢复
看板的总额度列。

#### 新增

- Raccoon（商汤小浣熊）每日活跃打卡：先读取当天 `daily_grant` 账单，已到账
  的账号不重复发送对话；需要时发送一次最小对话，最多轮询 6 秒确认 300 积分
  奖励，并按账号持久化状态。每天最多尝试两次、间隔 1 小时；开启
  `daily_active` 后默认在本地 09:00 / 21:00 执行，`daily_active_model`
  可覆盖打卡模型。
- 新增面板接口 `POST /raccoon/accounts/daily-active`。手动 `force` 可绕过
  每日次数/间隔限制，但不会重复打卡已到账账号。
- 看板新增 Raccoon 设置开关、每日活跃任务列、奖励卡和单账号打卡按钮。
- 看板顶栏恢复总额度列（可用 / 总积分 / 总额度）。

### English

Patch release adding the v1.6.6 Raccoon（商汤小浣熊） daily-activity check-in
to v2 and restoring the dashboard's total-quota column.

#### Added

- Raccoon daily-activity check-in: reads today's `daily_grant` bill first,
  sends one minimal chat only when needed, verifies the 300-point reward for up
  to six seconds, persists each account's state, and allows at most two
  attempts per day one hour apart. The opt-in `daily_active` setting runs at
  09:00 / 21:00 local; `daily_active_model` overrides the ping model.
- `POST /raccoon/accounts/daily-active` panel action. Manual `force` bypasses
  the daily attempt/interval limits but never re-pings an account whose reward
  already landed.
- Dashboard Raccoon settings toggle, daily-activity task column, reward card,
  and per-account check-in button.
- Dashboard top bar shows total quota beside total credits for both WorkBuddy
  realms (`可用 / 总积分 / 总额度`); the v2.0.1 asset only exposed total
  credits.

## [2.0.1] - 2026-11-11

### 中文

本次补丁聚焦上游协议对齐、账号安全和请求保真。

#### 新增

- `11140` 持久封禁：账号被上游判定封禁后，API 调度和自动任务立即停止，
  直到管理员手动重新启用；重启、token 刷新、重新导入和成功探测都不会清除
  该状态。
- 国际版 `deepseek-v4.1-flash` 出站别名映射到 `deepseek-v4.1-flash-sg`；
  目录、API Key 校验、响应和 `requested_model` 仍保留逻辑 ID。设置
  `WB_INTL_MODEL_ALIAS=0` 可关闭。
- DSH flow-map 支持 `.credentials.yaml` 的 `refs:`。
- 国内版 Kimi 支持 `$ref` / `$defs` 工具 schema 内联。
- 浏览器身份、Web 请求头和 ACP 请求形态对齐官方网页端（按账号浏览器画像、
  `X-Request-ID`、`session/new`、`set_mode`、`set_config_option`、完整
  prompt `_meta`、human pause）。

#### 修复

- CodeArts（遥遥领先）同账号模型 ID 大小写回退、仅 role 的 preflight 帧、
  SSE 积分耗尽停泊；手动停用在终态凭据错误后仍保留。
- 完成 `11151` 空文本防护，覆盖列表分片和嗅探出的字符串数组。
- 计费头清理只作用于 system/developer 消息；工具描述会被清洗；裸计费键和
  `11128` 正文不再触发旧改写。
- 旧式 reasoning 模型的推理镜像和 Responses 回放保真（相邻 reasoning 合并、
  内联 assistant reasoning/tool calls、工具边界清理）。
- Profile wrapper 兼容、桌面身份 `5.9.4` / CLI `2.165.0`、看板
  `X-Robots-Tag: noindex, nofollow`。

#### 验证

- `make check` 通过；v1 对齐套件和 v2 contract/oracle 套件保持全绿。

### English

Patch release focused on upstream protocol parity, account safety, and request
fidelity.

#### Added

- Persistent `11140` account bans: API dispatch and automatic tasks stop until
  an operator manually enables the account; restart, token refresh, re-import
  and successful probes do not clear it.
- Intl `deepseek-v4.1-flash` outbound alias to `deepseek-v4.1-flash-sg`; the
  logical id remains in the catalog, API-key checks, responses and
  `requested_model`. `WB_INTL_MODEL_ALIAS=0` disables it.
- DSH flow-map `refs:` support for `.credentials.yaml`.
- CN Kimi `$ref` / `$defs` tool-schema inlining.
- Browser identity, web headers and ACP request shape aligned with the official
  web client (per-account browser profiles, `X-Request-ID`, `session/new`,
  `set_mode`, `set_config_option`, full prompt `_meta`, human pause).

#### Fixed

- CodeArts model-ID casing fallback on the same account, role-only preflight
  frames, and SSE credit-exhaustion parking; manual disable survives terminal
  credential errors.
- Complete 11151 empty-text guard for list parts and sniffed string arrays.
- Billing-header cleanup is scoped to system/developer messages; tool
  descriptions are sanitized; bare billing keys and `11128` body text no longer
  get the old rewrites.
- Reasoning mirror for legacy-reasoning models and Responses replay fidelity
  (adjacent reasoning merge, inline assistant reasoning/tool calls, tool-boundary
  clearing).
- Profile-wrapper compatibility, desktop identity `5.9.4` / CLI `2.165.0`,
  dashboard `X-Robots-Tag: noindex, nofollow`.

#### Verification

- `make check` passes; v1 parity suites and the v2 contract/oracle suites remain
  green.

## [2.0.0] - 2026-11-11

### 中文

正式版。源码发布在 `ayeaaaa/mix2api` 的 `v2` 分支；当时 `main` 为
v1.6.5。所有者已批准正式发布，真实 Windows SCM 更新路径仍未验证，详见
`docs/gate-f.md`。

#### 修复

- Docker buildx 的 `linux/arm64` 构建继承自动 `TARGETARCH`，不再被 amd64
  默认值覆盖；arm64 镜像包含 AArch64 二进制，并在 QEMU 下通过健康检查。
- 发布身份统一为 `ayeaaaa/mix2api` 和 `ghcr.io/ayeaaaa/mix2api`；内嵌看板
  重新与 v1.6.5 字节一致，包括两个仓库链接。
- 最终 `2.0.0` 成为默认构建身份；compose 和打包示例使用 `v2.0.0` 标签。

#### 验证

- 真实 systemd 更新安装/回滚、真实归档更新、本地 registry 多架构推送/
  拉取、arm64 容器运行，以及本地 GitHub Actions `verify` dry-run。
- Windows amd64 二进制和 `.cmd` 更新钩子在 Wine 下验证；真实 Windows SCM
  执行仍待验证。
- `govulncheck`：无可达漏洞；一个不可达的 `x/sys` 模块发现记录在
  `docs/security-scan.md`。

### English

Final release. Source is published on branch `v2` of `ayeaaaa/mix2api`; `main`
remains v1.6.5. Owner approved the final release with the real Windows SCM
update path still unverified; see `docs/gate-f.md`.

#### Fixed

- Docker buildx `linux/arm64` builds now inherit the automatic `TARGETARCH`
  instead of shadowing it with an amd64 default; the arm64 image contains an
  AArch64 binary and passes the healthcheck under QEMU.
- Release identity is unified on `ayeaaaa/mix2api` and
  `ghcr.io/ayeaaaa/mix2api`; the embedded dashboard is byte-identical to v1.6.5
  again, including its two repository links.
- Final `2.0.0` is the default build identity; compose and packaging examples
  use the `v2.0.0` tag.

#### Verified

- Real systemd update install/rollback, real-archive update, local registry
  multi-arch push/pull, arm64 container runtime, and a local GitHub Actions
  `verify` dry-run.
- Windows amd64 binary and `.cmd` update hooks under Wine; real Windows SCM
  execution remains pending.
- `govulncheck`: no reachable vulnerabilities; one unreachable `x/sys` module
  finding is recorded in `docs/security-scan.md`.

## [2.0.0-rc.1] - 2026-11-10

Release candidate. **Not a final v2.0.0 release.** Gate F oracle, real-account
smoke, and CI workflow dry-run are still pending; see `docs/gate-f.md`.

### Added

- Go rewrite of the v1.6.5 gateway with a single CGO-free binary and embedded
  dashboard.
- Provider modules for WorkBuddy intl/cn, CodeArts, and Raccoon, including
  account pools, proxy slots, model catalogs, check-in/activity, credits,
  media, agents, probes, usage, logs, pricing, and update discovery.
- `mix2api version [--json|--short]` with linker-injected version, commit, and
  build date.
- Reproducible release tooling (`make dist`) for Linux amd64/arm64/armv7,
  Windows amd64, macOS amd64/arm64, OpenWrt amd64/arm64/armv7, and portable
  Unix/Windows archives, with `SHA256SUMS`, SPDX SBOM, and per-archive release
  manifests.
- Multi-stage Dockerfile (CGO=0, non-root UID 10001, healthcheck), compose
  examples for build/image deployments, `.env.example`, and deployment docs.
- Safe update executor (`mix2api update run/install/rollback/recover`) with
  fixed repository validation, checksum/manifest verification, complete
  backups, atomic replacement, transaction journal recovery, and stop/start
  hooks on Unix and Windows.
- Copy-only migration (`mix2api migrate`) and v1-compatible rollback
  (`mix2api rollback`) with JSON/JSONL/SQLite validation, source snapshots,
  destination locks, checksum receipts, dry-run, and atomic publish.
- Oracle harness for selected v1.6.5 outputs plus a dedicated-account smoke
  checklist and Gate F signoff template.
- 200-concurrent SSE load harness with first-byte percentiles, memory/CPU,
  usage rows, and SQLite log append evidence.
- Manual release workflow with explicit `publish` and `gate_f_signed` guards,
  multi-arch GHCR build, checksum verification, and release asset upload.

### Fixed

- v1.6.5 oracle parity: `/agents` picker semantics, `global_key_set`, and Codex
  path order; `/health` v1 readiness/media/identity fields; `/v1/models`
  `catalog` provenance; non-stream chat `elapsed_ms`/`first_chunk_at`; `/updates`
  null/empty defaults; persisted active-realm usage selection; and nonempty
  request logging for `/logs`.
- Update journal now records original hashes, existence, old paths, and
  completion state before and after each rename; recovery reconstructs the
  `.mix2api-old` sibling, including the exact original schema that omitted
  `old_path`/`existed`, persists verified progress per entry, and keeps the
  journal on mismatch.
- Final `2.0.0` is offered over a running `2.0.0-rc.N`; rollback to a retained
  RC backup is supported.
- ARMv7 GOARM spellings (`7`/`v7`/`armv7`) are compared as one family during
  update extraction, not only in the release helper.
- Migration rejects symlinked destination and receipt parents, treats fresh
  empty/truncated locks as live for a grace period, and keeps dry runs free of
  destination, lock, and receipt writes.
- Migration rejects symlink/real-path overlap, reclaims stale locks, stages the
  receipt before publishing, and leaves no destination when receipt staging
  fails.
- Rollback to a manifest-less version removes the newer manifest and
  synthesizes one when the backup version is known.
- Windows `.cmd`/`.bat` update hooks run through `cmd.exe /d /s /c` with the
  canonical quoted batch command line, so hook paths containing spaces stay
  intact; `.exe` hooks run directly.
- Release identity was unified on `ayeaaaa/mix2api-v2` for this candidate. The
  final `2.0.0` release moved the source, releases, compose examples, and
  updater to `ayeaaaa/mix2api` while keeping the dashboard byte-identical to
  v1.6.5.
- The release workflow rejects `v`-prefixed, leading-zero, build-metadata, or
  otherwise non-strict version inputs before building.
- `SOURCE_DATE_EPOCH` now fixes archive entry timestamps as documented, and an
  invalid value fails the build instead of silently choosing 1980.
- OpenWrt packages carry the target `PKGARCH`, append env vars through procd,
  and install the UCI config as `0600`.
- `SHA256SUMS` now covers the SBOM and release metadata in addition to every
  archive.

### Changed

- v2 defaults to the `2.0.0-rc.1` build identity; release builds override it
  with `-ldflags -X`.
- Packaging uses fixed archive timestamps/owners and sorted entries; fixed
  metadata builds are byte-identical.
- OpenWrt builds clamp the 100 GiB log-size cap to the platform `int` maximum
  so 32-bit armv7 compiles.

### Data compatibility

- Existing settings, account, state, usage, logs, pricing, media, agent, and
  update files keep their v1 shapes and unknown keys.
- `usage.jsonl` appends remain v1 JSONL; `logs.sqlite3` keeps the v1 schema.
- Migration copies data only; it never rewrites the source or converts values.
- Rollback produces a fresh v1-compatible directory; v1 and v2 never share a
  live directory.

### Security

- Release assets are checksum/manifest verified before update.
- Update extraction rejects traversal, symlinks, hardlinks, devices, special
  mode bits, oversized archives, and unlisted files.
- Update requests are create-only and validated; status/backup inventory files
  are bounded and owner-checked.
- Migration refuses symlinks/special files and detects source mutation during
  the copy.
- Added `SECURITY.md` with reporting and deployment hardening guidance.

### Known gaps

- Selected v1.6.5 oracle recordings have not been captured/committed.
- Real-account smoke on dedicated accounts has not been signed.
- Real service update install and Windows update hooks have not been exercised
  outside fake tests.
- v1.6.5 performance baseline comparison has not been recorded.
- The release workflow has not been dry-run in CI.

## [1.6.5] - upstream baseline

The Python v1.6.5 gateway remains the behavioral oracle and is not modified by
this project. See the original repository for its history.
