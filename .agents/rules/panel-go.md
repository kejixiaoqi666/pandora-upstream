---
globs:
  - "panel/**/*.go"
  - "panel/.golangci.yml"
---

# 面板 Go 代码的统一做法

设计依据是 `docs/architecture.md` 第 3、4 节，理由与写法见 `docs/style/go.md`。这里只记改代码时容易踩的点。

## 分层由 depguard 钉住

- `panel/.golangci.yml` 由 `go run ./tools/depguardgen` 按 `panel/internal/module/` 生成，不手改；加模块、改规则后重新生成（CI 用 `-check` 查漂移）。lint 报错照规则的 `desc` 改。模块之间只调 service，不 import 别的模块的 repo、model、handler、task、grpc、provider。
- handler 只经 `httpx.OK` / `Created` / `Accepted` / `NoContent` / `Fail` 写响应，不用 `gin.H`（forbidigo）。新的非 JSON 出口把写响应的几行抽到同包单独文件，在生成器里加路径再生成，不用 `//nolint`；清单见 `panel-http.md`。
- lint：`go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run ./...`。死代码：`bash .github/scripts/deadcode.sh panel ./cmd/pandora ./tools/...`（在仓库根跑），只剩测试在调的也算；测试辅助写在 `_test.go`，误报写进 `panel/.deadcode-ignore` 注明理由、不写行号。

## 模块与表属主

- 每张表一个属主模块（`docs/architecture.md` 4.1）。要别的模块的数据调属主 service 的批量读方法，一条 SQL，不逐行查。
- 依赖方向见 4.2。反向通知用构造时注入的接口或回调（如 order 的 `PaidHook`、subscription 的 `RosterNotifier`），不反向 import、不造事件总线。
- Webhook 事件只经 `internal/pkg/webhookevents`：模块持有 `webhookevents.Emitter`（`UseWebhookEvents` 注入），用 `webhookevents.Emit(ctx, s.events, …)` 发。
- 跨模块适配集中在 `panel/internal/app/adapters.go`，装配在 `wire.go`。
- 带 `Use*` 注入的 service 实现 `MissingPorts() []string`（返回缺的必需端口，用接口类型名；可选端口在注释里写为什么不算），并加进 `wire.go` 的 `checkPorts` 表，缺了拒绝启动。

## 事务

- 只经 `tx.Manager.Do`（已有事务就加入，只有最外层提交）；边界在 service 的公开方法。repo 经 `db.DB.Conn(ctx)` 取连接。
- 提交后的副作用（实时事件、节点纪元、入队、Kick）用 `tx.AfterCommit(ctx, key, fn)` 登记（回滚丢弃，key 非空时同一事务内去重，没有事务时立即执行），不在事务里直接发。
- READ COMMITTED 加显式行锁；状态更新带 `WHERE status = 旧状态`，影响 0 行当并发冲突。

## 库里留什么

- 约束进库（NOT NULL、CHECK、UNIQUE、外键、触发器 `deny_mutation` / `deny_delete`、账本配平 `assert_ledger_balanced`），状态机与编排在 Go。运行时只以 `pandora_app` 连库（`panel/deploy/configure-app-role.sql`），不为绕触发器换特权连接。没有 RLS、没有多租户。
- 改接口形状时同步改 handler 的 DTO 与前端对应的 zod schema，没有单独的契约文档。
- 依赖设置的进程内快照经 settings 的 `Use*ChangeListener` 在写路径的 `tx.AfterCommit` 里失效，不只靠 TTL、不加 Redis 频道（见 `module-settings.md`）。

## 错误

- 对外错误只有 `panel/internal/pkg/errs`：service 返回 `*errs.Error`（`errs.New` / `errs.Newf` / `errs.Wrap` / `errs.Invalid`），handler 交给 `httpx`；未知错误一律 500 `internal_error`，原因只进日志。新增码同时改前端 `panel/frontend/src/core/api-error.ts` 的 `SERVER_ERROR_CODES`（守卫 `TestServerErrorCodesMatchFrontend`）。
- 框架层出口也回信封：405 `method_not_allowed`（`httpx.NoMethod`）、413 `payload_too_large`（按 `*http.MaxBytesError`；支付回调与 Telegram webhook 仍回 400）、请求 ctx 到期的 5xx 由 `httpx.Errors` 改成 504 `timeout`。
- 约束违例只经 `db.ConstraintErrors`（`panel/internal/pkg/db/constraint.go`）翻成本模块哨兵，每个 repo 一张 `constraintErrs` 表；不自己判 pgconn 码或 `gorm.ErrDuplicatedKey`。`db.AsViolation` 只在 repo 里用，且不用在别的模块传上来的错误上；死锁与序列化失败用 `db.IsRetryable`。service 只用 `errors.Is(err, 本模块哨兵)`。
- LIKE / ILIKE 的用户输入经 `db.EscapeLike` / `db.ContainsPattern` 转义。

## 日志

- zap，带 req_id。请求日志只写路由模板（`c.FullPath()`），不写原始路径和查询串（订阅令牌在路径里）。
- 出站 HTTP 错误先过 `log.StripURL(err)` 再返回或记录。敏感字段名加进 `panel/internal/pkg/log/redact.go` 的表，不各处手抹。日志由 lumberjack 滚动，不配 logrotate。

## 加密

- 子密钥经 HKDF 派生，用途串是 `panel/internal/pkg/crypto/keys.go` 的 `Info*` 常量；新用途加新串，已落了存量数据的串不能改。
- 例外：两步验证恢复码复用 `InfoHMACIdentity`，靠前缀 `totp-recovery:<用户 id>:` 域分离；不改，改了已发的恢复码全失效。

## 钱

规则见 `docs/architecture.md` 第 6 节。库里 numeric(20,2) 元，repo 写入前 `money.Check` / `money.CheckNonNegative`（PG 会静默四舍五入）；/v1 JSON 是整数分，经 `money.FromCents` / `money.ToCents`；按比例的金额向零截断、只截一次，只在 service 里算，SQL 里不做金额算术。

## 实时推送

`panel/internal/pkg/realtime` 的事件只带 topic 与定位 id，客户端收到后经 REST 拉。新 topic 同步前端 `core/query.ts` 的 `REALTIME_TOPICS`（守卫 `TestRealtimeTopicsMatchFrontend`）。由属主 service 在提交后发，失败只记日志。

## Redis

- 客户端只经 `redisx.New` / `redisx.Options` 构造（打开 `ContextTimeoutEnabled`）。会话、鉴权在 Redis 故障时回 503 `service_unavailable`，不放行。
- 限流用 `internal/pkg/ratelimit` 的 `Limiter`，试错计数用同包的 `Counter`，不另写 Lua。

## 列表分页

offset 分页的 limit、offset 一律经 `internal/pkg/pagination.Parse(c, 缺省, 上限)`：非法值 422 `validation_failed`，超上限截断。

## 站点地址（主域名）

- 面板拼出去的链接（邮件、支付回调与回跳、订阅链接兜底、canonical、Telegram webhook、`{{siteUrl}}`、探测源）只经 settings 的 `SiteURL(ctx)`；来源核对、验签候选、回跳白名单用 `SiteURLAliases(ctx)`。消费方在已有的 settings 读取接口里加这两个方法，不另存配置、不加 `UsePublicBaseURL` 注入。细节见 `module-settings.md`。
- nginx、面板证书、节点连面板的地址（`node_channel.go`、`UsePdndDist`）只看配置的 `public_base_url`，不跟主域名走；运维顺序见 `panel/deploy/RUNBOOK.md` 第 15 章。
