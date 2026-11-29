# mix2api 通知中心设计

## 目标

给 mix2api 增加一套可配置的通知中心：账号/任务/额度/请求异常时及时通知，并按天、周、月发送用量汇总。支持 Telegram、邮件、通用 Webhook、PushPlus。

## 范围

### 通知渠道

四个渠道独立启用，所有启用的渠道接收同一批已启用事件：

- **Telegram**：bot token、chat id。
- **邮件**：SMTP host、port、username、password、from、to，支持 `starttls` / `ssl` / `none`。
- **Webhook**：URL、可选 HMAC-SHA256 secret；POST JSON。
- **PushPlus**：token、可选 topic。

配置页提供每个渠道/全部渠道的测试发送和最近发送结果。

### 事件与默认规则

| 事件 | 触发 | 默认去重 |
|---|---|---|
| 账号掉线 / 需要重新登录 | 账号 `needRelogin`、自动 disabled、refresh token 失效 | 同账号同原因 30 分钟 |
| 定时任务 / 签到失败 | scheduler job 返回错误 | 同任务 24 小时 |
| 积分 / 额度快耗尽 | 账号积分低于总量 10%，或已为 0 | 同账号同等级 24 小时 |
| 网关请求大量失败 | 5 分钟窗口至少 20 次请求且错误率 ≥20% | 15 分钟 |
| CodeArts / WorkBuddy 账号异常 | 自动 disabled、冷却、连续错误 | 同账号同原因 30 分钟 |
| 用量汇总 | 每日/每周/每月本地时间定时 | 每个周期一次 |

用量汇总默认：

- 每日 09:00，汇总昨天
- 每周一 09:00，汇总上周一至上周日
- 每月 1 日 09:00，汇总上月

所有时间、阈值、事件开关都可以在设置页修改。

### 通知内容

每条消息包含：

- 节点名（默认主机名，可配置）
- 事件类型和严重级别
- 账号/任务/模型/错误率等上下文
- 本地时间
- 用量摘要包含请求数、成功/失败、总 tokens、credit、成本（有价格时）

### 安全

- 通知配置写入 `accounts/notifications.json`，权限 0600。
- 面板只返回掩码和 `已设置` 状态；空输入表示保持不变，显式清除才删除 secret。
- 不在日志、错误消息或 API 回包中输出 bot token、SMTP 密码、Webhook secret、PushPlus token。
- Webhook 支持 HMAC-SHA256 签名；不跟随重定向。

## 已定实现口径

- **账号状态来源**：新增 `providers.NotificationAccountProvider` 可选接口，返回无副作用的账号快照；不直接调用可能触发自动领取/积分刷新的 `Overview`。第一版覆盖 WorkBuddy（含 cn/intl）和 CodeArts（含大陆/国际），Raccoon/Doubao 暂不纳入账号类事件。
- **账号事件区分**：`NeedRelogin` / 自动 disabled / refresh token 失效属于「掉线」；冷却、连续错误属于「异常」；手动 disabled 不通知。同一轮扫描的多个账号合并成一条消息，最多列 10 个账号。
- **请求失败统计**：节点全局 5 分钟窗口；只计 `failed` 和 `upstream_aborted`，不计 `client_aborted`；包含 chat、responses、messages、media 等所有 usage 记录。
- **定时任务**：包装 scheduler job，按 `providerID + realm + job name` 区分 CodeArts 国内/国际；忽略 `context.Canceled`、`context.DeadlineExceeded` 和 routine “already running/busy” 错误；同一任务 24 小时最多一条。
- **积分阈值**：WorkBuddy 用 `remain/size`，CodeArts 用 `remain/amount`；总量缺失或 <=0 时跳过低积分判断，`remain<=0` 单独作为「耗尽」等级。低积分和耗尽各按 24 小时去重。
- **去重与重启**：按事件键持久化 last-sent 时间到 `accounts/notifications-state.json`（0600）；条件恢复时清除该键。日/周/月摘要分别持久化最后发送周期；错过多周期只补最近一个周期，避免重启后补发历史。
- **测试与保存**：测试发送使用已保存配置（不支持未保存表单直接发送）；secret 留空表示保持，显式 `clear_*` 才清除；「恢复默认」只重置事件、阈值和汇总时间，不删除渠道凭据。
- **Webhook 契约**：POST JSON `{id,event,severity,title,message,node,ts,data}`；`Content-Type: application/json`；可选 `X-Mix2API-Signature: sha256=<hex(timestamp+"."+body)>` 和 `X-Mix2API-Timestamp`；2xx 成功，429/5xx 重试，不跟随重定向。
- **轮询间隔**：账号监控固定 2 分钟；错误率检查在每次 usage record 上增量计算，不额外轮询。

## 架构

新增 `internal/platform/notify`：

- `config.go`：配置结构、默认值、校验、脱敏 View、持久化。
- `channels.go`：四个 channel adapter，统一 `Send(ctx, Message) error`。
- `service.go`：异步通知队列、去重、重试、最近发送状态、测试发送。
- `monitor.go`：账号轮询、请求错误率窗口、日/周/月摘要定时器。
- `job.go`：包装 `scheduler.Job`，捕获任务失败。

数据来源：

- 账号异常：定时调用各 provider 的 `Overview(ctx,false)`，把 `accounts` JSON 归一化；不导入具体 provider 实现。
- 请求错误：挂到 `usage.Recorder.AfterRecord`，按 `RecordInput.Outcome/Error/Status` 统计。
- 定时任务：`providerJobs()` 返回的 job 外面包一层 notifier wrapper。
- 用量摘要：复用 `usage.Service.Analytics`，用 custom range 计算上一日/周/月，不重复实现统计逻辑。

API：

- `GET /notifications/settings`
- `POST /notifications/save`
- `POST /notifications/test`
- `GET /notifications/status`

全部走现有 panel session 门禁。

## 设置页

新增顶部设置分组「通知」，放在「自动化」和「稳定性」之间：

- 通知总开关、节点名
- 渠道卡片：Telegram / 邮件 / Webhook / PushPlus
- 事件开关
- 阈值（低积分百分比、错误率、最小请求数、窗口、去重时间）
- 汇总时间
- 「发送测试」「保存」「恢复默认」

沿用现有设置页样式，不引入新前端框架。

## 非目标

- 不做每个渠道独立的事件订阅矩阵（第一版所有启用渠道接收同一批事件）。
- 不做短信、WhatsApp、PWA push。
- 不做跨节点去重/集中式通知服务器；每个节点独立发送。
- 不把通知历史写入数据库；最近结果在内存中，详细审计走现有日志页。
- 不改 provider 的调度、账号状态或请求协议。

## 验收

- 四个渠道都能单独测试发送，失败只影响该渠道。
- 事件开关关闭后不发通知；开启后按默认去重规则发送。
- 账号掉线、任务失败、低积分、错误率、异常账号均能产生一次通知。
- 日/周/月摘要使用正确的时间窗口和本地时区。
- 配置保存后重启仍生效；secret 不出现在 API 回包或日志。
- 设置页在中文、正体中文、英文下都能正常显示。
- dashboard hash/oracle 更新，`make check`、`make race` 通过。
