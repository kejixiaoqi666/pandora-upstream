# Go 风格指南（后端）

这篇讲后端 Go 代码为什么这么写、怎么写、常见写错的样子。读者是人；AI 读的硬约束在根 `AGENTS.md`、`pdnd/AGENTS.md` 和 `.agents/rules/*.md`（面板 Go 的统一做法在 `.agents/rules/panel-go.md`），那里只写「不许什么、守卫叫什么」，理由写在这里。两边说法对不上时以代码为准，并把文档改对。

- 主要讲面板（`panel/`，module `github.com/aegispanel/aegis`）。节点端 pdnd（`pdnd/`，module `github.com/aegispanel/nodeagent`）有不同的地方单独标出。
- 每条约定后面的「出处」是它的家：规则文件、AGENTS.md 的小节，或体现它的代码。规则细节去那里看，这里不复述。
- 界面叫法和代码名字的对应见 [术语表](../glossary.md)。

## 1. 分层

**约定。** 面板每个模块是 `model/`、`repo/`、`service/`、`handler/`（还有 `task/`，node 有 `grpc/`、`protocol/`，subscription 有 `render/`，payment 有 `provider/`）。handler 只绑定参数、调 service、写响应；service 放业务规则、状态机和事务边界；repo 是唯一用 GORM 的地方；model 只有字段和标签。

**为什么。** 换栈前的旧代码里，handler 里就有状态机、拼 SQL、生成密钥（`docs/architecture.md` 第 10 节末尾列了一串），同一条规则在两个入口各写一份、口径慢慢分叉。分层以后，业务规则只在 service 一处，HTTP、gRPC、asynq 三种入口都调它；SQL 只在 repo 里，查性能问题时只看一个目录。

**机器怎么守。** 分层由 golangci-lint 的 depguard 钉住，不靠评审。规则文件 `panel/.golangci.yml` 由 `panel/tools/depguardgen` 从 `panel/internal/module/` 的目录生成，不手改；CI 用 `-check` 查漂移。规则名（`handler-no-db`、`service-no-gorm`、`module-<名>-boundary` 等）见 `.agents/rules/panel-go.md`「分层由 depguard 钉住」。

**常见写错。**

- 在 handler 里顺手查一次库，或在 service 里 import `gorm.io/gorm` 拼查询。lint 会红；正确做法是在 repo 加一个方法。
- 想绕开 lint 加 `//nolint`。写响应的非 JSON 出口有白名单，加新出口要把那几行抽到同包单独文件，在生成器里加一条路径（`.agents/rules/panel-go.md`「分层由 depguard 钉住」、`.agents/rules/panel-http.md`「handler 与 DTO」）。
- 写一个只为「看起来分层」的转发层。根 `AGENTS.md`「架构规矩」第 2 条：面板是一个进程，不为模块化拆进程、拆包。

**事务也在这一层定。** 事务边界只在 service 的公开方法上，经 `tx.Manager.Do`：ctx 里已有事务就加入，只有最外层提交；repo 一律经 `db.DB.Conn(ctx)` 取连接，所以跨模块调 service 也在同一个事务里（`panel/internal/pkg/tx/tx.go`、`panel/internal/pkg/db/db.go`）。提交后才该发生的事（发实时事件、入队任务、推节点纪元）用 `tx.AfterCommit` 登记，回滚时自动丢弃。

- 为什么：事务里直接入队，回滚了任务照样跑，会出现「订单没建成、通知发出去了」。`AfterCommit` 让副作用和数据同生共死。
- 常见写错：被别的 service 调的方法自己再开一个独立事务，结果调用方回滚时它已经提交。
- 出处：`.agents/rules/panel-go.md`「事务」；`docs/architecture.md` 3.3。

## 2. 模块边界

**约定。** 每张表只有一个属主模块（表见 `docs/architecture.md` 4.1）。别的模块要数据，调属主模块 service 的批量读方法；不 import 别人的 repo、model，也不在自己的 SQL 里 JOIN 别人的表。依赖方向见 4.2；需要反向通知时，用构造时注入的接口或回调，不反向 import、不造事件总线。

**为什么。** 一张表有两个写入方，约束和状态机就只能写在库里或者写两份。属主唯一以后，「订阅什么时候算生效」只在 subscription 里定义一次，别的模块问它。

**怎么写。**

- 反向通知的现成例子：order 结算后经 `PaidHook` 回调 commission 计佣，subscription 的 `RosterNotifier` 由 node 实现（`.agents/rules/panel-go.md`「模块与表属主」）。
- 把一个模块的 service 包成另一个模块要的接口，集中写在 `panel/internal/app/adapters.go`，装配在 `panel/internal/app/wire.go`。
- 带 `Use*` 注入的 service 实现 `MissingPorts() []string`，`wire.go` 里的 `checkPorts` 统一检查，缺了就拒绝启动（例：`panel/internal/module/order/service/service.go` 的 `MissingPorts`）。漏注入在启动时就暴露，不等到某个请求走到那条路才 nil 指针。
- Webhook 事件只经 `panel/internal/pkg/webhookevents` 一套。

**常见写错。**

- 为列表页逐行调别的模块（N+1）。属主模块提供一条 SQL 的批量读方法（`docs/architecture.md` 4.3）。
- 在 SQL 里 JOIN 别的模块的表。depguard 只看 import，查不到 SQL 里的越界，靠评审守。
- 为了省事在 `internal/pkg` 里放业务逻辑：`pkg-no-business` 规则不许 `internal/pkg` 依赖模块。

出处：根 `AGENTS.md`「架构规矩」第 2 条；`.agents/rules/panel-go.md`「模块与表属主」；`docs/architecture.md` 第 4 节。

## 3. 接口与 DTO

**约定。** 每个接口在 handler 包里单独定义请求与响应 DTO，不把 model 或 service 结构直接序列化，不把请求体直接解码进 service 的输入类型。JSON 键名就是前端契约；改接口形状时同步改 handler 的 DTO 和前端对应的 zod schema，没有单独的契约文档。

**为什么。** 直接序列化 model，加一列就把它发出去了，包括不该给前端看的列；直接把请求体解码进 service 输入，前端就能填 service 内部字段。DTO 是一道显式的白名单。

**怎么写。**

- DTO 是 handler 包里不导出的类型，名字是 `<动作><对象>Request` / `Response`，如 `panel/internal/module/appearance/handler/` 里的 `saveThemeRequest`、`listThemesResponse`。
- 请求体经 `httpx.BindJSON`（1 MiB 上限、`DisallowUnknownFields`），格式校验失败回 422 `validation_failed`，`fields` 写中文；业务校验在 service。
- 成功响应不包信封，直接回 DTO，只经 `httpx.OK` / `Created` / `Accepted` / `NoContent` 写；不用 `c.JSON`、`gin.H`（forbidigo 拦）。
- 列表分页的 `limit`、`offset` 只经 `pagination.Parse(c, 缺省, 上限)` 解析（`panel/internal/pkg/pagination`）。
- 钱在 JSON 里是整数分（见第 7 节）。

**密钥类字段只写不读。** 渠道凭据、SMTP 口令、机器人令牌这类值，库里经 `Sealer` 封存；给后台展示的读接口不解封，只回「设置了没有」。例：`panel/internal/module/payment/handler/dto.go` 的 `providerResponse` 只有 `has_credentials`、`has_webhook_secret`，没有密钥本身。改的时候请求里用 `*string`：nil 不改，空串清除，其余是新值；审计只记 `secret_changed: true`，不记值。出处：`.agents/skills/add-setting/SKILL.md` 第 7 步；`.agents/rules/module-payment.md`（渠道凭据经 AAD 加密封存）。

- 常见写错：为了让管理员「核对一下」把明文或密文回显出来。后台会话一旦被拿到，所有密钥跟着泄露。

出处：根 `AGENTS.md`「技术栈」最后一条；`.agents/rules/panel-http.md`「handler 与 DTO」；`docs/architecture.md` 第 10 节。

## 4. 错误

**约定。** 对外错误只有 `panel/internal/pkg/errs` 一套：封闭的码表，每个码对应一个 HTTP 状态和一句中性的中文文案。service 返回 `*errs.Error`，handler 交给 `httpx` 写统一信封 `{"error":{code,message,fields?,request_id?}}`；不是 `*errs.Error` 的一律当 500 `internal_error`，原因只进日志。

**为什么。** 前端按码处理（弹登录、刷新、显示字段错误），码表封闭才能两边对齐：前端 `panel/frontend/src/core/api-error.ts` 的 `SERVER_ERROR_CODES` 与 Go 的码表由 `errs` 包的 `TestServerErrorCodesMatchFrontend` 对照。未知错误一律 500，是为了不把 SQL、内部路径之类的东西漏给调用方。

**怎么写。**

- 四个构造函数（`panel/internal/pkg/errs/errs.go`）：`errs.New(码)` 用缺省文案；`errs.Newf(码, 文案)` 用自定义文案，文案会原样给用户看；`errs.Wrap(码, 原因)` 带一个只进日志的内部原因；`errs.Invalid(fields)` 是字段级 422。
- 模块的业务错误写成包级哨兵变量，名字 `ErrXxx`，集中在 service 包的一个文件里。例：`panel/internal/module/order/service/types.go` 的 `ErrSamePlanUseRenewal`、`ErrQuoteChanged`、`ErrStateChanged`。调用方用 `errors.Is(err, 哨兵)` 判。
- 库的约束违例只经 `db.ConstraintErrors` 翻译成本模块的哨兵：每个 repo 一张 `constraintErrs` 表，按约束名或 SQLSTATE 映射（例：`panel/internal/module/ledger/repo/repo.go`；实现在 `panel/internal/pkg/db/constraint.go`）。

**常见写错。**

- 在 repo 里 import pgconn 自己判错误码，或用 `gorm.ErrDuplicatedKey` 逐个判断。
- 对别的模块传上来的错误调 `db.AsViolation`：翻译后的哨兵用 `%w` 包着原 PgError，会把别人的违例当成自己的。
- `errs.Newf` 的文案里写内部结构（表名、字段名、英文报错）。文案是给用户看的。
- 新增一个码只改 Go 不改前端，守卫测试会红。

出处：`.agents/rules/panel-go.md`「错误」；`docs/architecture.md` 第 10 节。

## 5. 错误包装

**约定。** 往上传错误时用 `fmt.Errorf("<哪一步>: %w", err)` 加一层中文上下文，保留错误链；要变成对外错误时用 `errs.Wrap(码, err)`，原因进日志、不给用户。例：

- `panel/internal/module/order/task/task.go`：`fmt.Errorf("订单超时释放: %w", err)`。
- `panel/internal/module/order/service/reserve.go`：`errs.Wrap(errs.Internal, fmt.Errorf("order: 订单号碰撞 %s: %w", o.OrderNo, err))`，内层说清哪一步，外层定对外的码。

**为什么。** 用 `%w` 才能让 `errors.Is` / `errors.As` 穿过包装认出哨兵和 `*errs.Error`（`errs.Error` 自己实现了 `Unwrap`）；`httpx.Errors` 把带 `context.DeadlineExceeded` 的 5xx 改写成 504 `timeout`，也靠错误链（`.agents/rules/panel-go.md`「错误」）。

**常见写错。**

- 用 `%v` 包装，链断了，上层判不出哨兵，最后一律变成 500。
- 每层都 `errs.Wrap` 一次。对外的码只在最靠近业务含义的那一层定一次，下面几层只加上下文。
- 把出站 HTTP 的错误原样往上传。URL 里可能带渠道密钥或 Bot Token，先过 `log.StripURL(err)`（`panel/internal/pkg/log/redact.go`）。

## 6. 日志、配置、req_id 与 context

### 6.1 日志

**约定。** 面板只用 zap，logger 放在 ctx 里，经 `log.From(ctx)` 取（`panel/internal/pkg/log/log.go`）；生产代码不用标准库 `log`、`log/slog`（depguard `stack-no-stdlog`）。脱敏由 `NewRedactingCore` 按键名表统一做，加新的敏感字段名就加进 `panel/internal/pkg/log/redact.go` 的表里。服务日志由进程内 lumberjack 滚动。

**字段怎么起名。** 键名用小写下划线，写对象 id 而不是对象内容：代码里最常见的是 `order_id`、`user_id`、`provider`、`server_id`、`node_id`、`reason`。`req_id` 不用自己写，入口中间件已经挂在 logger 上（见 6.3）。请求日志只写路由模板（`c.FullPath()`，字段 `route`），不写原始路径、完整 URL 和查询串，因为订阅令牌就是路径的一段（`panel/internal/pkg/httpx/middleware.go`）。

**常见写错。**

- 用 `zap.L()` 打日志：拿不到 req_id，这条日志和请求对不上。
- 把整个结构体、请求体打进日志，里面可能有口令或令牌。
- 自己把敏感值抹成 `***` 再打，而不是把键名登记进脱敏表；下一个人换个写法就漏了。

**pdnd 不一样。** 节点端用标准库 `log/slog`，由 `pdnd/main.go` 的 `installLogger` 设成进程缺省；日志里不落完整用户 IP 和凭据，对端地址经 `maskRemoteAddr` 截到 IPv4 /24、IPv6 /48（`.agents/rules/pdnd-kernel.md`「连接失败观测链」）。

出处：`.agents/rules/panel-go.md`「日志」；`docs/architecture.md` 14.2。

### 6.2 配置

**约定。** 配置用 viper：`/etc/pandora/config.yaml` 加 `PANDORA_` 前缀的环境变量覆盖。秘密（`panel/internal/pkg/config/load.go` 的 `secretKeys`）只能来自环境变量或 `*_FILE`，写在配置文件里启动失败。校验集中在 `panel/internal/pkg/config/validate.go`，不散到各模块。`env` 缺省是 production。

**为什么。** 配置文件常被拷来拷去、贴进工单，秘密不放在里面；缺省 production 是失败即关：忘了设环境时拿到的是最严的行为，而不是开发模式的回显验证码。

**常见写错。** 在模块里自己读环境变量，或者自己写一段校验。站点地址这类后台可改的值不在配置里，走 settings 的 `SiteURL(ctx)`（`.agents/rules/panel-go.md`「站点地址」）。

出处：`.agents/rules/panel-app.md`「配置」；`docs/architecture.md` 14.1。

### 6.3 req_id

**约定。** 每个请求带一个 req_id，从入口一路带到日志、错误响应、gRPC 元数据和队列任务：

- HTTP：`RequestID` 中间件接受合法 UUID 形式的 `X-Request-ID`，否则生成 UUIDv7（`panel/internal/pkg/reqid/reqid.go` 的 `Normalize`），写进 ctx、响应头和 logger。
- 节点 gRPC：元数据键 `x-request-id`（`reqid.MetadataKey`），面板侧在 `panel/internal/module/node/grpc/interceptors.go` 取出放进 ctx；pdnd 每条流带一个新的（`pdnd/panel/session.go`）。
- asynq：`jobs.NewTask` 从 ctx 取 req_id 写进载荷外层，处理器的 `jobs.Middleware` 再放回 ctx 和日志；定时任务载荷不带 req_id，每次运行生成新的（`panel/internal/pkg/jobs/jobs.go`）。

**为什么。** 用户报一个错误，手里只有页面上显示的 request_id；有了它就能把一个请求和它入队的任务、它触发的节点推送在日志里串起来。只收 UUID 形式是为了不把任意字符串写进日志。

**常见写错。**

- 不经 `jobs.NewTask` 自己 `asynq.NewTask`，任务日志里的 req_id 就断了。
- 给周期任务的载荷加时间戳或随机字段：`asynq.Unique` 的键是载荷的 md5，加了就去不了重（`.agents/rules/panel-app.md`「后台任务」）。

出处：根 `AGENTS.md`「技术栈」；`docs/architecture.md` 第 10 节「req_id」。

### 6.4 context 传递

**约定。** ctx 作为第一个参数一路往下传，它带着这几样东西，不另外传参：

| ctx 里有什么 | 放的人 | 取的方法 |
| --- | --- | --- |
| 当前事务 | `tx.Manager.Do` | repo 里 `db.DB.Conn(ctx)` |
| 带 req_id 的 logger | 入口中间件（`log.WithReqID`） | `log.From(ctx)` |
| req_id | 同上 | `reqid.From(ctx)` |
| 客户端 IP、UA | `RequestID` 中间件（`reqmeta.With`） | `reqmeta.From(ctx)` |
| 请求的期限 | `httpx.Timeout` | ctx 自己 |

**为什么。** 审计、限流、登录记录都要 IP，沿调用链一层层传参会让每个函数签名都多两个参数，漏传一层就记成空。事务放在 ctx 里，跨模块调 service 才能自动加入同一个事务。

**怎么写。**

- 审计取来源：`panel/internal/module/audit/service/service.go` 用 `reqmeta.From(ctx)`。
- 多个请求共享一次读库（缓存加载、singleflight）时，从调用方 ctx 派生、但不随某一个调用方取消：`context.WithTimeout(context.WithoutCancel(ctx), 超时)`。例：`panel/internal/module/settings/service/switches.go`、`panel/internal/module/settings/service/site_url.go`。否则第一个请求的用户关了页面，其他等着的请求一起失败。
- Redis 客户端只经 `redisx.New` 构造，它打开 `ContextTimeoutEnabled`，ctx 的期限才对命令生效（go-redis 缺省不看）（`.agents/rules/panel-go.md`「Redis」）。

**常见写错。**

- 在请求路径里用 `context.Background()` 开新链：事务、req_id、期限全丢。
- 把 IP、操作人当参数一路传下去。
- 测试里用 `testkit.TxCtx` 时忘了它的 `AfterCommit` 钩子不执行（`.agents/rules/panel-pg-tests.md`）。

## 7. 钱

**约定。** Go 里用 `shopspring/decimal`，库里 `NUMERIC(20,2)`，单位元，不用浮点；/v1 的 JSON 是整数分。全系统只有人民币。余额和账务的变动只走只追加的账本，配平在库里检查。完整规则 R1–R12 在 `docs/architecture.md` 第 6 节。

**为什么。** 浮点算不准分；PostgreSQL 遇到多余的小数会静默四舍五入，`CHECK (amount = round(amount, 2))` 永远成立，所以库里拦不住，只能在写入前拦（R2）。账本只追加，是为了任何一笔钱的来龙去脉都能从分录重算出来。

**怎么写。** 都在 `panel/internal/pkg/money/money.go`：

- 写入前 `money.Check` / `money.CheckNonNegative`。
- 进出 JSON 用 `money.FromCents` / `money.ToCents`。
- 按比例的金额用 `money.MulRatio` / `money.ApplyBP`，向零截断，每个公式只在最后一步截一次（R3、R4）。唯一的例外是向用户加收的支付手续费，向上取整（`panel/internal/module/payment/service/surcharge.go`）。
- 比值取最小用交叉相乘或 `big.Rat`，不先除出小数再比（R5）。
- 渠道的金额字符串用 `money.ParseProvider` / `money.FormatProvider`。

**常见写错。**

- 在 SQL 里做金额算术（`SUM(amount) * 0.1`）。金额只在 service 的领域计算里算（R4）。
- 写死 `/100`（R12）。
- 直接改余额缓存不记分录，或者为了「清理」去 UPDATE / DELETE 账本表：这些表挂着 `deny_mutation` 触发器，运行角色也没有权限（见第 8 节）。
- 改记账写路径时打乱「先锁科目、再插分录」的顺序，后台余额流水的顺序会错（`.agents/rules/module-order-ledger.md`「账本与佣金」）。

出处：根 `AGENTS.md`「技术栈」「架构规矩」第 4 条；`.agents/rules/panel-go.md`「钱」。

## 8. 迁移

**约定。** 迁移是 goose 版本化 SQL，放在 `panel/db/migrations/`，嵌进二进制，`pandora migrate up|down|status` 执行；不用 GORM AutoMigrate。每个迁移都有 `-- +goose Down`，确实不可逆的在 Down 里写明原因。CI 跑 up → down → up。改已有表的迁移开头 `SET LOCAL lock_timeout`，文件头写清锁与耗时、预检、失败回滚三段。

**为什么。** AutoMigrate 只会加不会减，也不会写约束和触发器；版本化 SQL 让库的每一步都可审、可回退。`lock_timeout` 是为了拿不到锁就失败重来，而不是排在业务事务后面把整张表堵住。

**约束进库。** 能进库的约束都进库：NOT NULL、CHECK、UNIQUE、外键；证据类表（账本、审计、流水）挂 `deny_mutation()`，允许改状态、不许删的表挂 `deny_delete()`（两个函数在 `panel/db/migrations/00001_base.sql`）。业务状态机和编排在 Go 里。运行时只以 `pandora_app` 连库，权限由 `panel/deploy/configure-app-role.sql` 收窄；不要为了绕开触发器换特权连接。

**范本。** `panel/db/migrations/00016_commission_review.sql`、`00024_node_alive_by_subscription.sql`（文件头三段）；`00023_node_retention.sql`（保留期清理的 SECURITY DEFINER 函数）。

**常见写错。**

- Down 里对只追加的表 DELETE：语句级触发器对空表也拒，直接 DROP 或保留行。
- 函数体、DO 块没用 `-- +goose StatementBegin` / `StatementEnd` 包住，goose 按分号切错。
- 新加 SECURITY DEFINER 函数忘了在 `configure-app-role.sql` 的白名单里登记，grants 会失败。
- 在迁移里写针对 `pandora_app` 的 GRANT / REVOKE。新表由收敛脚本自动收权。

写迁移的完整步骤用 new-migration skill（`.agents/skills/new-migration/SKILL.md`）。出处：根 `AGENTS.md`「架构规矩」第 3、4 条；`.agents/rules/panel-migrations.md`；SQL 的性能坑见 `.agents/rules/sql-performance.md`。

## 9. 命名

下面只收仓库里已经统一的叫法。

| 东西 | 写法 | 例子与出处 |
| --- | --- | --- |
| 业务错误哨兵 | 包级变量 `ErrXxx`，集中在 service 包 | `panel/internal/module/order/service/types.go` |
| handler 的 DTO | 不导出，`<动作><对象>Request` / `Response` | `panel/internal/module/appearance/handler/` |
| 注入端口 | `UseXxx` 方法注入，`MissingPorts()` 报缺的端口，端口名用接口类型名 | `.agents/rules/panel-go.md`「模块与表属主」 |
| 连库的测试文件 | `*_pg_test.go` | `.agents/rules/panel-pg-tests.md` |
| 迁移文件 | 五位递增编号加下划线小写名，如 `00068_subscription_drop_templates.sql` | `panel/db/migrations/` |
| asynq 任务类型 | `模块:动作`，保留期任务是 `retention:<对象>` | `.agents/rules/panel-app.md` 的分钟表 |
| 派生子密钥的用途串 | `pandora/<用途>/v1`，新用途新加一个，已落库的不能改 | `panel/internal/pkg/crypto/keys.go` |
| JSON 键、日志字段键 | 小写下划线 | 第 3 节、第 6.1 节 |
| 错误码 | 小写下划线，如 `validation_failed`、`internal_error` | `panel/internal/pkg/errs/errs.go` |

**常见写错。** 把注入端口命名成 `SetXxx`，或者自己在 `New` 里检查 nil：漏掉 `MissingPorts` 的登记，启动检查就管不到它。

## 10. 测试写法

**约定。**

- 纯函数和多分支的逻辑写表驱动用例：`cases := []struct{...}`，`for _, tc := range cases`（或 `c`），需要分开报告时用 `t.Run`。例：`panel/internal/pkg/money/money_test.go`、`panel/internal/pkg/db/constraint_test.go`。
- 连 PostgreSQL 的用例放在 `*_pg_test.go`，经 `testkit.DB(t)` 拿库；没给 `PANDORA_TEST_DATABASE_URL` 时整体跳过，跳过不等于通过。用例默认用 `testkit.TxCtx(t, d)`，结束回滚；要测真实提交（并发、提交后钩子）时才直接用 `testkit.DB`，开头 `testkit.Truncate`。Redis 用 `testkit.Redis(t)` 起 miniredis（`panel/internal/pkg/testkit/testkit.go`）。
- 夹具只用虚构数据：仓库是公开的（根 `AGENTS.md`「红线：仓库公开」）。
- 证明测试真的在测：把被测代码临时改回错误写法，确认新用例变红再改回来。
- 给测试用的辅助函数写在 `_test.go` 里；只有测试在调的生产函数会被死代码检查报出来（根 `AGENTS.md`「架构规矩」第 6 条）。
- 不写扫源码文本的「契约测试」；分层和边界交给 depguard（根 `AGENTS.md`「架构规矩」末段；`docs/architecture.md` 第 16 节）。两端各写一份的口径，用两边的用例表对齐（`.agents/rules/cross-module-contracts.md`）。

**为什么。** 表驱动让「再加一个边界」只是加一行，评审时一眼看出漏了哪种输入。PG 用例跑真库，是因为约束、触发器、锁序这些东西用 mock 测不出来。

**常见写错。**

- 提交了数据的用例按全表计数断言。同包的用例共用一个库，要按自己建的 id 查。
- 用 `testkit.TxCtx` 测 `AfterCommit` 里的行为，钩子不跑，测了个空。
- 本地没起数据基座，看到 PG 用例 skip 就当通过。

出处：`.agents/rules/panel-pg-tests.md`；`docs/architecture.md` 第 16 节；怎么跑见 verify skill（`.agents/skills/verify/SKILL.md`）。

## 11. 注释用中文

**约定。** 代码注释用中文。注释写「为什么」和「谁定的」：仓库里大量决定以「用户 某月某日 定」的形式写在注释或规则里，例如 `panel/internal/module/order/service/settle.go`、`archived.go` 里的注释。

**为什么。** 维护的人用中文交流；产品规则的来历写在代码旁边，下一个人改之前知道这是有意的，而不是当成 bug 修掉。

**常见写错。** 注释复述代码在做什么；或者写了英文的 TODO 却没人跟进。错误文案、`errs.Newf` 的文案同样是中文，而且是给用户看的，要中性。

出处：根 `AGENTS.md`「什么时候问用户」第一句。

## 12. 单文件不超过 800 行

**约定。** 单个 `.go` 文件不超过 800 行（含测试）。超了按主题拆分，不加豁免；只有 fork 来的 `pdnd/internal/reality/**`、`pdnd/internal/realityquic/**` 豁免，为了能合上游。改豁免表要用户授权。

**守卫。** panel 的 `panel/tools/refactorcheck/linelimit_test.go`（逐文件豁免表 `lineLimitExemptFiles`，现在为空）和 pdnd 的 `pdnd/linelimit_test.go`（整目录豁免 `lineLimitExemptDirs`）。两份口径相同：按 `wc -l` 数换行、含测试。

**为什么。** 文件长了，评审和合并冲突的代价按行数涨；拆分迫使人按主题想清楚一个文件管什么。

**怎么拆。** 按主题拆，例如 order 的 service 拆成 `cancel.go`、`settle.go`、`reserve.go`、`amounts.go`……；测试按场景拆，如 `change_pg_test.go`、`change_more_pg_test.go`、`change_concurrency_pg_test.go`（都在 `panel/internal/module/order/service/`）。只挪代码时用 refactorcheck 给出「行为没变」的机器证据（`.agents/rules/tools-refactorcheck.md`）。

出处：根 `AGENTS.md`「仓库约定」。

## 13. 不留死代码

没有调用方的代码、只剩测试在用的函数、被替换的旧做法，当场删掉，不注释掉、不留着备用；换掉一种做法就删掉旧的，不留双轨。守卫是 golangci 的 `unused` 和 `.github/scripts/deadcode.sh`（误报登记在 `panel/.deadcode-ignore`、`pdnd/.deadcode-ignore`，写明理由）。出处：根 `AGENTS.md`「架构规矩」第 6 条、「取舍原则」最后一条。

## 本文没写的

- 删除对象的统一做法（没被引用的真删、被引用的软删、删除前的预检接口）还在规划里，落地后再补进来。现在各对象怎么删，以各模块的规则文件为准。
- 前端的写法另见 `docs/style/frontend.md`。
