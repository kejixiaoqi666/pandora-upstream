# 面板（panel）约定

读 `panel/` 下任何文件时生效。前一半是分层、模块边界与事务，后一半是错误、日志、钱等统一做法。各模块、页面、迁移、部署脚本的约定在 `.agents/rules/`，按路径加载。

# 面板分层、模块边界与事务

设计稿 `docs/architecture.md` 第 3、4 节是依据；这里只记改代码时容易踩的点。

## 分层由 depguard 钉住
写法见 `docs/style/go.md` 第 1、13 节。
- 规则在 `panel/.golangci.yml`，由 `go run ./tools/depguardgen` 按 `panel/internal/module/` 的目录生成，不手改；加模块、改规则后重新生成，CI 用 `-check` 查漂移。改规则改生成器。
- 几条通用规则：`handler-no-db`（handler、task、grpc 不碰 gorm、`internal/pkg/db`、`internal/pkg/tx`）、`service-no-gorm`（service 不碰 gorm 与 `internal/pkg/db`，事务只经 `internal/pkg/tx`）、`model-plain`、`pure-packages`（`render`、`protocol` 不依赖任何模块与库）、`pkg-no-business`（`internal/pkg` 不依赖模块与 app）、`httpx-no-db`（中间件不碰库）。
- 每个模块一条 `module-<名>-boundary`：不许 import 别的模块的 repo、model、handler、task、grpc、provider，模块之间只调 service（测试可以用别的模块的 repo 装真 service、用支付 provider 造验签回调）；`module-<名>-entry`：本模块的 handler、task、grpc 也不许 import 本模块的 repo 与 model。
- 技术栈规则：`stack-conventions` 禁 chi、pgxpool；`stack-no-stdlog` 禁生产代码用 `log`、`log/slog`（日志用 zap；测试里 pebble 之类要 `*log.Logger` 的夹具可用）；`stack-no-database-sql` 禁生产代码用 `database/sql`（`internal/app/migrate.go`、`internal/pkg/testkit`、`db/migrations` 例外，测试不管）；`stack-no-pgx` 禁 `github.com/jackc/pgx`（含 pgconn，测试同样适用；只有 `internal/pkg/db`、`testkit`、`migrate.go`、`db/migrations/migrations_test.go` 例外）。
- 写响应由 forbidigo 钉住（同一份生成器模板，`analyze-types: true` 按类型匹配 `gin.Context` / `gin.ResponseWriter` 的方法，`smtp.Client.Data` 之类同名方法不误报）：handler 只经 `httpx.OK` / `Created` / `Accepted` / `NoContent` / `Fail` 写，不用 `gin.H`。非 JSON 出口的白名单在模板的 `exclusions.rules`（按文件路径）；加新的非 JSON 出口时把写响应的几行抽到同包单独文件，在生成器里加一条路径再重新生成，不用 `//nolint`。清单见 `.agents/rules/panel-http.md`。
- lint 命令：`go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run ./...`。
- 死代码：CI lint job 在仓库根跑 `bash .github/scripts/deadcode.sh panel ./cmd/pandora ./tools/...`（golang.org/x/tools 的 deadcode，不带 `-test`）：从 main 出发到不了的函数都报，只剩测试在调的也算。给测试用的辅助函数写在 `_test.go`；误报（编译期断言、防御性的 `String` / `GoString` 脱敏）写进 `panel/.deadcode-ignore` 并注明理由，模式不写行号，失效的模式脚本也判红。

## 模块与表属主
写法见 `docs/style/go.md` 第 2 节。
- 每张表只有一个属主模块（表见 `docs/architecture.md` 4.1）。要别的模块的数据，调属主 service 的批量读方法，一条 SQL，不逐行查。
- 依赖方向见 4.2。反向通知用构造时注入的接口或回调（如 order 的 `PaidHook` 回调 commission，subscription 的 `RosterNotifier` 由 node 实现），不反向 import、不造事件总线。
- Webhook 事件口只有 `internal/pkg/webhookevents` 一套：发事件的模块持有 `webhookevents.Emitter` 字段（`UseWebhookEvents` 注入），经 `webhookevents.Emit(ctx, s.events, …)` 发，不在模块里再定义事件接口或 nil 判断的包装。
- 跨模块的适配（把一个模块的 service 包成另一个模块要的接口）集中在 `panel/internal/app/adapters.go`，装配在 `wire.go`。
- 带 `Use*` 注入的 service 都实现 `MissingPorts() []string`：返回还没注入的必需端口名（端口名用接口类型名），可选端口（如只在 serve 里装的、可以是 nil 的、配置值）在方法注释里写明为什么不算。`wire.go` 的 `buildServices` 末尾经 `checkPorts` 统一检查，缺了就拒绝启动；新加带 `Use*` 的 service 要加进那张表，不在各处各写一份检查。

## 事务
写法见 `docs/style/go.md` 第 1 节「事务也在这一层定」。
- 事务只经 `tx.Manager.Do`：ctx 里已有事务就加入，只有最外层提交。事务边界在 service 的公开方法；被别的 service 调的方法加入调用方事务。
- repo 一律经 `db.DB.Conn(ctx)` 取连接（有事务取事务）。
- 提交后的副作用（发实时事件、推节点纪元、入队任务、Kick 投递）用 `tx.AfterCommit(ctx, key, fn)` 登记：回滚丢弃，key 非空时同一事务内去重；ctx 里没有事务时立即执行。不要在事务里直接发。
- 隔离级别 READ COMMITTED 加显式行锁；状态更新带 `WHERE status = 旧状态`，影响 0 行当并发冲突。

## 库里留什么
迁移写法见 `docs/style/go.md` 第 8 节。
- 约束类的进库：NOT NULL、CHECK、UNIQUE、外键、追加写触发器 `deny_mutation` / `deny_delete`、账本配平 `assert_ledger_balanced`。业务状态机与编排在 Go。
- 运行时只以 `pandora_app` 连库（`panel/deploy/configure-app-role.sql` 收窄），不要为了绕开触发器换特权连接。没有 RLS、没有多租户。
- 前后端接口以代码为准：改接口形状时同步改 handler 的 DTO 与前端对应的 zod schema，没有单独的契约文档。
- 进程内快照的失效同样走注入：settings 的 `UseSiteChangeListener`（appearance 清入口页快照）、`UseSubscriptionExtrasListener`（subscription 清拉取快照）、`UseHomeChangeListener`（app 层 `customer_home.go` 清用户端首页快照；home 组、注册方式（`SetRegistration`）与注册总闸 `auth.registration`（`SetSwitch`，值变了才调）提交后调，套餐变动只靠 30 秒 TTL，站点名走 appearance 的快照、不重复失效）、`UseSiteURLChangeListener`（主域名改了以后 notify 重新注册 Telegram webhook；settings 自己的主域名快照在同一个提交后钩子里先失效），写路径在 `tx.AfterCommit` 里同步调用；serve 单实例、后台写都在 serve 里，不加 Redis 频道。新加「依赖设置的进程内快照」时照这条接，不让它只靠 TTL。

# 面板的统一做法：错误、日志、加密、钱、实时、Redis、站点地址

## 错误
写法见 `docs/style/go.md` 第 4、5 节。
- 对外错误只有 `panel/internal/pkg/errs` 一套：封闭的码表、HTTP 状态和中性中文文案。service 返回 `*errs.Error`（`errs.New` / `errs.Newf` / `errs.Wrap` / `errs.Invalid`），handler 交给 `httpx` 写信封；未知错误一律 500 `internal_error`，原因只进日志。
- 前端 `panel/frontend/src/core/api-error.ts` 的 `SERVER_ERROR_CODES` 按同一张表解析，新增码两处同改；守卫是 `errs` 包的 `TestServerErrorCodesMatchFrontend`。
- 框架层的出口同样回信封：错方法 405 `method_not_allowed`（引擎开 `HandleMethodNotAllowed` 并挂 `httpx.NoMethod`，带 `Allow` 头）；请求体超限 413 `payload_too_large`（`httpx.BindJSON` 与幂等中间件按 `*http.MaxBytesError` 判；支付回调与 Telegram webhook 的超限照旧 400，对方不解析信封）；请求 ctx 到期（`httpx.Timeout`）后 handler 报的 5xx 且错误链含 `context.DeadlineExceeded`，由 `httpx.Errors` 改成 504 `timeout`——handler 自己另设的短期限到期不算。前端没有信封时按状态兜底（405/413/504 各对应上面的码，502/503 是 `service_unavailable`）。
- 库的约束违例只经 `db.ConstraintErrors`（`panel/internal/pkg/db/constraint.go`）翻译成模块哨兵：各 repo 一张 `constraintErrs` 表（按约束名 ByName、按 SQLSTATE ByCode），不自己 import pgconn 判码、不用 `gorm.ErrDuplicatedKey` 一类逐个判断；要看码用 `db.AsViolation`（只在 repo 里），死锁与序列化失败用 `db.IsRetryable`。service 只用 `errors.Is(err, 本模块哨兵)` 判；翻译后的哨兵用 `%w` 包着原 PgError，对别的模块传上来的错误调 `db.AsViolation` 会把它的违例当成本模块的。
- LIKE / ILIKE 的用户输入一律经 `db.EscapeLike` / `db.ContainsPattern` 转义 `\ % _`，不再各写一份。

## 日志
写法见 `docs/style/go.md` 6.1 节。
- zap，字段带 req_id。请求日志只写路由模板（`c.FullPath()`，未匹配写 `-`），不写原始路径、完整 URL、查询串：订阅令牌是路径段。
- 出站 HTTP 失败先过 `log.StripURL(err)`（只留 scheme://host）再返回或记录，渠道密钥、Bot Token 可能在 URL 里。
- 敏感键名脱敏由 `NewRedactingCore` 统一做（键名表在 `panel/internal/pkg/log/redact.go`），加新的敏感字段名加进表里，不要各处手抹。
- 服务日志由进程内 lumberjack 滚动，不要再给它们配 logrotate。

## 加密
- 主密钥只做根：子密钥经 HKDF 派生，用途串是 `panel/internal/pkg/crypto/keys.go` 的 `Info*` 常量（`InfoSeal`、`InfoHMACIP`、`InfoHMACNodeDevice`、`InfoSS2022ServerPSK` 等）。新用途新加一个 info 串，不复用已有的；已落了存量哈希或密文的 info 串不能改。
- 有意的例外：两步验证恢复码的 HMAC（identity `two_factor.go`）复用 `InfoHMACIdentity`，靠前缀 `totp-recovery:<用户 id>:` 做域分离（同一 info 下已有 `audit-email:`、`purged-email:` 的先例）。不改：改 info 会让已发出的恢复码全部失效。

## 钱
- 规则见 `docs/architecture.md` 第 6 节，写法见 `docs/style/go.md` 第 7 节。改钱的代码必须知道：库里 numeric(20,2) 元，repo 写入前 `money.Check` / `money.CheckNonNegative`（PG 会静默四舍五入，库里拦不住）；/v1 JSON 是整数分，经 `money.FromCents` / `money.ToCents` 换算；按比例的金额向零截断、只截一次，只在 service 的领域计算里算，SQL 里不做金额算术。

## 实时推送
- `panel/internal/pkg/realtime`：事件只带 topic 与定位 id，不带业务数据，客户端收到后经 REST 拉，权限过滤留在 REST。topic 常量在 `realtime.go`，新增 topic 同步前端 `core/query.ts` 的 `REALTIME_TOPICS`；守卫是 `realtime` 包的 `TestRealtimeTopicsMatchFrontend`。
- 由属主 service 在提交后发（`Publisher.Changed` / `Publisher.Notify`，配合 `tx.AfterCommit`）。发布失败只记日志，不回滚业务。

## Redis
- 客户端一律经 `redisx.New` / `redisx.Options` 构造：打开 `ContextTimeoutEnabled`，读写、拨号、等池超时收在同一量级，ctx 期限才对命令生效（go-redis 缺省不看 ctx 期限）。
- 会话、鉴权在 Redis 故障时回 503 `service_unavailable`，不放行。
- 限流用 `internal/pkg/ratelimit` 的 `Limiter`；试错计数（先占名额再验、通过后 `Reset`、没结论 `Release`，可选「第 N 次把期限改成暂停时长」）用同包的 `Counter`，不在模块里另写 Lua 计数器。

## 列表分页
- offset 分页的列表接口，limit、offset 一律经 `internal/pkg/pagination.Parse(c, 缺省, 上限)` 解析（游标分页、Top-N、导出上限不在此列）：非法值回 422 `validation_failed`，超上限截到上限。不手写 strconv，不把分页参数当字符串绑定。

## 站点地址（主域名）
- 面板拼出去的链接（邮件链接、支付回调与回跳、订阅链接兜底、canonical、Telegram webhook、内容 `{{siteUrl}}`、探测的用户端源）只经 settings 的 `SiteURL(ctx)` 取（以 / 结尾）；人机验证来源核对、CoinPayments 验签候选、回跳白名单用 `SiteURLAliases(ctx)`（当前、改后 30 天内的上一个、配置的，去重）。消费方在自己已有的 settings 读取接口里加这两个方法，不另存配置字符串、不加 `UsePublicBaseURL` 一类注入。
- 值：后台站点设置的 `site.url`（`settings/service/site_url.go`），空就回落配置的 `public_base_url`。只收 `scheme://host[:port]`，生产只收 https，开发环境也收 http；不支持子路径（用户端与后台都在根 / 下发、回调与订阅路径从根拼，nginx 不跟这个设置走，填子路径只会让链接 404）。主机名转小写、去末尾的点与默认端口，只收 IP 字面量或 `a-z0-9-.` 组成的名字（中文域名填 punycode）。
- 写：沿用 `POST /v1/settings/site`。新值非空且与存的不同时，事务外先经 `internal/pkg/safehttp`（生产拦内网与回环）GET `<新地址>/v1/site-config`：5 秒、不跟随跳转、200 + `application/json` + 带 `registration_mode`，不过回 422 `fields.url`「这个地址打不开本面板」；清空不核对。改动另写审计 `site.url_changed`（新旧值与生效值，域名不是秘密），同时把改之前的生效值写进 `site.url_previous`、把「认到什么时候」（改时 + 30 天，`siteURLPreviousFor`）写进 `site.url_previous_until`；过期或缺期限的旧值不进别名（旧域名停续后可能被别人注册）。
- 读：进程内快照，本进程提交后（`tx.AfterCommit`）立即失效，worker 等别的进程最多晚 30 秒（`siteURLTTL`）；读库失败回落配置值并 Warn，不缓存失败。用 `testkit.TxCtx` 的用例提交钩子不跑，改值之前别先读 `SiteURL`。
- nginx、面板证书、节点连面板的地址（`node_channel.go`、`UsePdndDist`）只看配置的 `public_base_url`，不跟主域名走；`grep -rn PublicBaseURL panel/internal` 只该剩 config、`wire.go` 的 `UseSiteURLConfig`、这两处与测试。运维顺序见 `panel/deploy/RUNBOOK.md` 第 15 章。
