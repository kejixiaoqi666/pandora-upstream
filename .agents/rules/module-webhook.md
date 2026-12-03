---
globs:
  - "panel/internal/module/webhook/**"
  - "panel/internal/pkg/webhookevents/**"
---

# 出站 Webhook（webhook）

- 后台叫「Webhook」（设置 → Webhook 页签）。面板只把业务事件以 HMAC 签名的 HTTP POST 推给对方自己的服务，不在进程内加载插件代码。签名 `Sign`（`service/guard.go`）是 `sha256=` + HMAC-SHA256(密钥, 时间戳 + "." + 正文)，头是 `X-Pandora-Event`、`X-Pandora-Delivery`、`X-Pandora-Timestamp`、`X-Pandora-Signature`。
- 代码目录改名了，落库与对外的名字有意沿用旧前缀 plugin（`service/service.go` 包注释），不要跟着改：表 `plugin_hooks`、`plugin_hook_deliveries`（迁移 `00031_plugin.sql`）；任务 `plugin:dispatch`、`retention:plugin`；路由 `/v1/plugin-hooks`；幂等 scope `plugin_hook_save`；审计 `plugin.hook.save` / `plugin.hook.delete`；密钥封存 AAD `plugin_hook:<code>`。
- 事件口只有 `panel/internal/pkg/webhookevents` 一套：发事件的六个模块（order、subscription、identity、support、giftcard、notify）持有 `webhookevents.Emitter` 字段，经各自 `service/webhook_events.go` 的 `UseWebhookEvents` 注入（`internal/app/wire.go`），`MissingPorts` 报 `WebhookEvents`；发事件一律 `webhookevents.Emit(ctx, s.events, …)`（e 为 nil 时什么都不做，只给单测），不在模块里再定义事件接口。
- `Emit`（`service/emit.go`）在调用方事务里只写一条 INSERT：给启用且订阅了该事件的钩子各插一行 queued 投递，`(hook_id, dedupe_key)` 冲突忽略（同一钩子同一去重键只投一次）；写进了新行才 `tx.AfterCommit` 入队一次 `plugin:dispatch`（固定 TaskID `plugin:dispatch:kick`），另有每分钟的周期任务兜底。事件与业务同生共死：`Emit` 出错时调用方让业务事务失败。
- 可订阅事件是 `service/service.go` 的白名单 `Events`（`KnownEvent`）：未登记的事件 `Emit` 直接报错，保存钩子时 422。加事件要同时在白名单登记。
- 派发 `Dispatch`（`service/dispatch.go`）全局只许一个实例：`repo/lock.go` 的 `WithDispatchLock` 用事务级 `pg_try_advisory_xact_lock`，抢不到直接跳过。认领 `ClaimDue`（`FOR UPDATE SKIP LOCKED`）即算一次尝试、租约 10 分钟，每批 10 条、至多 50 批，逐条发；租约过了仍 queued 且尝试用尽的由 `FailExhausted` 置 failed。
- 结果：2xx 记 sent；4xx 或尝试用尽（缺省 5 次，可设 1–10）即终态 failed；其余按 `backoff` 1、2、4、8、16 分钟退避，封顶 30 分钟。派发任务的处理函数从不返回错误（`task/task.go`），否则归档的任务会一直占住固定 TaskID。
- 防 SSRF 在 `service/guard.go`：保存时 `validateEndpoint`（生产只收 https、不许带用户名口令，并解析域名查内网）只是提前提示；真正的防线是拨号时 `checkDialAddr`（按实际连接的 IP 拦环回、内网、链路本地、组播与 `blockedPrefixes`，防 DNS 重绑定）。HTTP 客户端不走代理、不跟随跳转。`AllowPrivate` 只在开发环境为 true（`wire.go`）。
- 拦截错误 `blockedAddrError` 的 `Error()` 不带地址，地址只经 `blocked_addr` 字段进日志；出站错误先过 `plog.StripURL`；审计只记 `endpoint_host`，不记完整地址与密钥。
- 签名密钥只写不读：新建没填时生成 `whsec_…`，只在这次保存响应里显示一次，这次的幂等认领经 `CompleteUnreplayable` 完成，明文不进幂等表。
- 有「发送测试」：`POST /v1/plugin-hooks/:code/test` → `TestHook` 同步发一条 `panel.test`，不落投递表，记审计 `notify.test_sent`（kind `plugin_hook`），非 2xx 回 422。
- 保留期：`retention:plugin` 每天 03:56 UTC（`task/task.go`），按后台「数据保留」的 `delivery_days`（缺省 90 天）删投递记录、不看状态，经 `jobs.PurgeInBatches` 分批。
