---
globs:
  - "panel/cmd/**"
  - "panel/internal/app/**"
  - "panel/internal/pkg/config/**"
  - "panel/internal/pkg/jobs/**"
---

# 进程装配、配置与后台任务

## 一个二进制
- `panel/cmd/pandora` 只调 `app`；子命令在 `panel/internal/app/root.go` 注册：`serve`、`worker`、`migrate`（up / down [--to N] / status / manifest / verify [--upto N]：up、down 先按账表对账，见 `panel-migrations.md`；manifest 只读、不读配置不连库；verify 只读，最后一行 `verify-result: …` 与退出码 0 / 3 / 4 是部署脚本的契约；确认变量 `PANDORA_MIGRATIONS_VERIFIED` 只从环境读）、`admin`（create、reset-password、grant、revoke、list、has-admin）、`backup`、`fleet`（servers、upgrade、revert、withdraw、rollout，见下「本机运维套接字」）。
- `serve`：public（缺省 127.0.0.1:9000）、admin（127.0.0.1:9001）两个 HTTP 监听加节点 gRPC（`grpc.node.addr` 缺省 `:9443`，面板自己终结 mTLS，不经 nginx）。SSE hub、节点会话、心跳都在进程内，按单实例设计。
- 本机运维套接字（`http.ops.socket`，缺省空 = 不监听；`app/ops_socket.go`）：serve 在一个 unix 套接字上另起第三个引擎，只挂 `route.OpsModule` 注册的几条（`GET /v1/servers`、`POST /v1/servers/upgrade`、`POST /v1/servers/revert`、`POST /v1/servers/withdraw`，节点端收敛的 `GET` / `PATCH /v1/servers/rollout` 与 `PUT` / `DELETE /v1/servers/rollout/excluded/:id`；全表由 `TestOpsEngineRoutes` 钉着），给面板机上的 `pandora fleet` 用（节点会话只在 serve 进程里，命令行直连库下发不了；后台管理员的口令也不放面板机，用户 12-11 定）。
  - 鉴权只有「连得上」：文件 0600、属主面板账号（`listenOpsSocket`），目录由 serve 单元的 `RuntimeDirectory=pandora`（0750）给，路径由同一个单元的 `PANDORA_HTTP_OPS_SOCKET` 给，所以只有 root 与面板账号能用。引擎上没有 `Authenticate`，不挂 `RequireAuth` 与按账号认领的幂等；后台只读模式（`AdminWritesGate`）照样拦它的写。
  - 来源地址恒为空（`localOrigin`）：gin 对 unix 套接字上的请求一律信任转发头，不清空的话本机进程带个 `X-Forwarded-For` 审计就记成匿名访客；清空后审计的 `fillActor` 记成系统。
  - 往套接字上加路由先改 `TestOpsEngineRoutes` 那张表（它列全了：上面能调什么就是全部权限）。守卫：`ops_socket_test.go`（路由表、来源地址、文件权限与残留文件、命令的输出与退出码）、`ops_socket_pg_test.go`（真引擎真套接字：审计记成系统、到不了别的接口、只读模式）、`config/ops_socket_test.go`（单元的路径、运行目录与 `config.DefaultOpsSocket` 同值）。
  - `pandora fleet` 不读配置、不连库，`--socket` 缺省 `config.DefaultOpsSocket`。输出缺省是制表符分列、一行一条、没有表头、空值写 `-`（列的顺序见各子命令的 `--help`），`--json` 原样给出响应；退出码 0 请求做完、1 面板拒绝或出错、4 连不上套接字（面板没在跑或正在重启）。列与退出码是面板机上脚本的契约，改了要同步用它的脚本。
- 域名分工（`app/domain_roles.go` + `pkg/domainrole`，挂在 public 引擎上）：主机表是进程内快照，`domainRolesTTL`（5 秒）过期重算；订阅域名分组保存提交后经 subscription 的 `OnDomainsChanged` 立刻作废（`invalidate`，带代号，作废期间算出的旧表不算新鲜），官网、通信、支付域名改完仍最多 5 秒生效。订阅类主机：登记的订阅域名，加上「有零售链接会回落到官网域名」时的官网域名（subscription 的 `LinksFallBackToSite`：没有缺省组、缺省组没有域名、或分给用户组的组没有域名；只登记了分销域名也算回落），否则这些用户的链接在官网域名上被拒成 404。守卫 `domain_roles_test.go`。
- 开发构建（`go build -tags dev`，产物 `panel/bin/pandora-dev`，dev-server skill 用）：`dev_*.go` 带 `//go:build dev`，多出 `/__dev` 接口（`dev_routes.go` 挂到两个引擎根下，只认 `env=development`，否则只记警告不挂）、自检（`dev_preflight.go`）和 `pandora dev seed|integrity`（`dev_seed.go`：种子数据全经各模块 service 与账本写，一个事务，管理员已在就跳过）。正式构建由 `dev_off.go`（`//go:build !dev`）给空的 `mountDev`、`addDevCommands`。正式构建里不能出现这些代码，守卫是 `dev_build_test.go`（按发布参数真编，二进制里搜不到路由、种子口令与函数名（审计动作名不算：后台安全页的动作表里本来就有），`-tags dev` 的对照编译搜得到；`build-release.sh` 与 `release.yml` 不许带 `-tags`）、`dev_off_test.go`、`dev_routes_test.go`。dev 文件的 lint 与测试在 CI 里单独按 `dev` 标签跑一遍（panel-newstack.yml）。
- `worker`：asynq Server 与 Scheduler，Scheduler 只在 worker 里跑一份；重活放 worker，serve 只管请求。
- 停机：先让 SSE 长连接结束再 Shutdown HTTP（否则一直等到超时），gRPC 停之前先关节点会话。新加的常驻循环要挂在同一个停机流程里。

## admin 子命令
- 「第一个管理员从哪来」只走 `pandora admin create`，只在服务器本机跑，不做成 HTTP 接口。
- 口令只从标准输入读（`--password-stdin`），不加 `--password` 参数：进程参数会进 ps 与 shell 历史。安装器靠 `has-admin` 的退出码判断要不要问（见 `.agents/rules/deploy-scripts-host.md`）。

## 配置
- viper：`/etc/pandora/config.yaml` 加 `PANDORA_` 前缀环境变量覆盖。秘密（`panel/internal/pkg/config/load.go` 的 `secretKeys`：JWT 密钥、主密钥等）只能来自环境变量或 `*_FILE`，写在配置文件里启动失败。
- 第三方库自己读、绕过 `PANDORA_` 的环境变量登记在用它的包里，启动时经 `loadBase`（连库的 serve、worker、migrate、admin 共用）对已设置的打告警，只记变量名：pgx 的登记在 `panel/internal/pkg/db/driver_env.go`（`PGSSLCERTMODE`，pgx 5.13 起读；连接串里的 sslcertmode 优先）。
- 校验集中在 `panel/internal/pkg/config/validate.go`：production 下 HTTP 监听必须绑回环、`public_base_url` 必须 https、pprof 地址只能是回环。新加的校验写在这里，不散到各模块。
- `env` 缺省 production（失败即关）；本地开发与 CI 显式设 `PANDORA_ENV=development`。
- pprof 只开在独立回环地址（`startPprofServer` 用自己的 mux，不用 `DefaultServeMux`），不挂到业务路由：堆里有明文密钥。

## 后台任务（asynq）
- 约定在 `panel/internal/pkg/jobs`：载荷外层带 `req_id`（`NewTask` 从 ctx 取），处理器经 `Middleware` 把 req_id 放进 ctx 与日志；模块经 `Register` 挂任务与周期。
- 定时任务的载荷不带 req_id、字节固定（`newPeriodicTask`），由 `Middleware` 每次运行生成新的：一次运行一个 req_id，`asynq.Unique`（键是载荷的 md5）在重启前后也能去重。不要给周期任务载荷加随机或时间字段。
- 保留期清理的分批循环用 `jobs.PurgeInBatches(ctx, batch, maxBatches, purge)`（不满一批或到批数上限停，ctx 取消即停），各 task 包只留自己的批大小与批数常量，不手写循环；service 的清理方法收 `limit` 参数，批大小由 task 定。删到批数上限时由 `jobs.BacklogMiddleware` 记当天一笔、连续 3 天进告警中心；任务失败（别的表出错、ctx 被取消）也照记，ctx 已取消时用独立的短时限 ctx 记，任务照样返回原来的错误（守卫 `TestBacklogMiddlewareRecordsCappedOnError`）。
- 周期任务带 `asynq.Unique`、`MaxRetry(0)`（下一个周期就是重试）；队列 critical / default / low，分配见 `docs/architecture.md` 第 12 节。库里的 `SKIP LOCKED`、租约、状态条件仍是第二道保险，不要因为有 Unique 就删掉。

## 每日任务分钟表（Scheduler 用 UTC）
每天一次的任务各占一分钟，不许两个落在同一分钟；新加或改时间先改这张表，再改 `task.go` 的 `Cronspec` 与对应 `task_test.go`，`docs/architecture.md` 第 12 节那行跟着改。

| UTC | 任务类型 | 所在 |
|---|---|---|
| 03:40 | `retention:idempotency` | `module/idempotency/task` |
| 03:41 | `retention:audit` | `module/audit/task` |
| 03:43 | `retention:behavior` | `module/behavior/task` |
| 03:44 | `retention:node` | `module/node/task` |
| 03:47 | `retention:identity` | `module/identity/task` |
| 03:50 | `retention:subscription_fetch_log` | `module/subscription/task` |
| 03:53 | `retention:notify` | `module/notify/task` |
| 03:56 | `retention:plugin` | `module/webhook/task` |
| 03:57 | `retention:activity_daily` | `module/report/task` |
| 03:59 | `retention:payment_unverified_events` | `module/payment/task` |

- 配置、req_id 与 context 的写法另见 `docs/style/go.md` 第 6 节。
- MCP 入口（`internal/app/mcp.go`）：后台引擎上 `POST /v1/mcp`，挂在发布开关 `release.admin.mcp`（种子关）后面，官方 go-sdk 的无状态 Streamable HTTP、只回 JSON。三个工具 `list_endpoints`、`admin_get`、`admin_request`（只给可写令牌，自动带幂等键）都在进程里转成一次后台请求、再过一遍后台引擎的全部中间件（令牌门、只读模式、审计），不另写业务逻辑；响应超过 256KB 截断，非 JSON（CSV 导出）不转。客服令牌（`mcp_support.go`）接管全部待回复工单，只有 `list_tickets`、`read_ticket`、`reply_ticket`、`escalate_ticket`：只给分类、状态、有没有在用套餐与对话，正文里的链接、邮箱、UUID、IP、长密钥打码；回复带这些或网址就不发，一条客户消息只回一次（幂等键用那条消息的 id），转人工后不再回，直到人工再改状态（认 `SetStatus` 写的系统消息「客服将工单标为…」，改那句文案要一起改）；要多给字段先想清楚客户能不能借 AI 套出来。`POST /mcp` 在只读模式放行表里，因为里面每次调用各自再过只读门。
