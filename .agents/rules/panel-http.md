---
globs:
  - "panel/internal/module/*/handler/**"
  - "panel/internal/pkg/httpx/**"
  - "panel/internal/pkg/ratelimit/**"
  - "panel/internal/pkg/route/**"
  - "panel/internal/pkg/authn/**"
  - "panel/internal/pkg/reqmeta/**"
  - "panel/internal/module/idempotency/**"
  - "panel/internal/module/realtime/**"
---

# HTTP：路由、中间件、幂等、限流

## 中间件链
- 两个引擎（public、admin）都由 `panel/internal/app/serve.go` 的 `newEngine` 建，顺序：`RequestID` → `OpsMark` → `AccessLog` → 指标 → `Recovery` → `Errors` → `SecurityHeaders` → `Concurrency` → `Timeout` → 引擎专属（admin 先 `AdminWritesGate`，再 `Authenticate` → `DomainGuard`）。SSE `/v1/events` 不占并发名额、不设请求超时（`isStream`）。
- 第三个引擎在本机运维套接字上（`app/ops_socket.go` 的 `newOpsEngine`，`panel-app.md`「本机运维套接字」）：`RequestID` → `localOrigin`（来源地址清空）→ `AccessLog` → 指标（`server="ops"`）→ `Recovery` → `Errors` → `Timeout` → `AdminWritesGate`。没有登录，路由经 `route.OpsModule` 注册、不传 Kit。
- 服务器限额：请求头 64 KiB（`serve.go` 的 `maxHeaderBytes`）；JSON 请求体 1 MiB（`httpx.MaxBodyBytes`，回调与 webhook 各自 LimitReader）；超时、并发、连接池在 config 缺省值里（`internal/pkg/config/load.go`），改 `database.max_conns` 缺省要同步 `deploy/postgresql-pandora.conf` 的 `max_connections` 预算（serve 30 + worker 10）与 RUNBOOK 的连接预算一节。节点 gRPC 每条连接最多 16 条流（`node/grpc/server.go`）。用户端、后台监听经 `serve.go` 的 `listenHTTP` 建，每条连接的发送缓冲定在 `httpSendBuffer`，不随内核 tcp_wmem 自动调大：套接字内存算在 serve 的 cgroup 里（12-12 节点轮次 36 台同时下载节点端，sock 320MB 被 OOM 杀掉；守卫 `TestHTTPListenerCapsSendBuffer`）。量 serve 的内存看 cgroup 的 `memory.stat`（含 `sock`），不只看 Go 堆。
- 安全响应头只在 `httpx.SecurityHeaders`（nosniff、X-Frame-Options、Referrer-Policy、COOP/CORP same-origin、Permissions-Policy、no-store；生产加 HSTS 一年、不带 includeSubDomains；路径是 `/v1` 或 `/v1/…` 时加 `X-Robots-Tag: noindex, nofollow`，入口页与静态资源不加，由入口页的 meta robots 与 robots.txt 管）。订阅拉取（`subscription/handler/subscribe.go`）在 handler 开头自己加同一个 `X-Robots-Tag`：所有两段路径都进那里，真假路径（含伪装 404）带的头一样。入口页的 CSP 在 `internal/pkg/webapp`（`indexCSP`）；webapp 不读设置，用户端入口页经 `webapp.WithExtraSources` 由 app 装配注入额外来源（`internal/app/customer_csp.go`：只在开了人机验证时追加所选那家的固定来源；只读服务商一键、不解封 secret，进程内缓存：成功 30 秒、读失败 5 秒，本进程保存注册设置后（`SignupGeneration` 变了）立即重读，同一时刻只有一趟读库（singleflight，不持锁、上限 2 秒）；CSP 变了 ETag 跟着变）。HSTS 不放 nginx：location 一旦写了自己的 `add_header` 就不继承 server 级的。
- 路由级中间件经 `route.Kit` 传给每个模块（`panel/internal/pkg/route/route.go`）：`RequireAuth`、`Idempotency(scope)`、`Switch(code)`、`Site()`（防御中心对公开入口的判定，`Guard` 没装配时放行）。模块之间不互相 import handler。
- 幂等中间件读请求体的上限是 `idempotency/service.MaxBodyBytes`，超限回 413 `payload_too_large`。
- 顺序固定：`RequireAuth` 在最前，降级开关门排在 `Idempotency` 之前（开关关着回的错不占幂等键）。
- 后台不分权限：`RequireAuth` 在 admin 上就是「已登录的管理员」，没有权限码、角色。
- 后台没有「操作前再输一次口令」这一层（11-30 定彻底删除，不加回来）：后台写只挂 `RequireAuth`，要防重放的再挂幂等；破坏性操作的确认在前端。

## 来源地址
- 引擎只信 nginx 覆写的 `X-Real-IP`（`TrustedPlatform`，不解析 X-Forwarded-For），所以两个 HTTP 监听在生产必须绑回环（`panel/internal/pkg/config/validate.go` 强制）。
- IP、UA 由 `RequestID` 中间件写进 ctx（`reqmeta.With`），审计、限流、登录记录用 `reqmeta.From(ctx)` 取，不沿调用链传参。

## handler 与 DTO
- 开发构建专用的路由（`/__dev`，`//go:build dev`）由 `internal/app/dev_routes.go` 挂到引擎根下，不进 `/v1`、不进路由表的鉴权清单；正式构建里不存在（见 `panel-app.md`）。
- handler 只做绑定、校验、调 service、写响应。每个接口在 handler 包里单独定义请求与响应 DTO，不把 model 或 service 结构直接序列化，不把请求体直接解码进 service 输入。JSON 键名就是前端契约。
- 请求体经 `httpx.BindJSON`（1 MiB、`DisallowUnknownFields`），校验失败 422 `validation_failed`，`fields` 写中文；业务校验在 service。
- 成功响应不包信封：直接回 DTO，状态码表达结果，经 `httpx.OK` / `Created` / `Accepted` / `NoContent` 写；要录进幂等表的经 `idemsvc.JSON`。handler 里不直接调 `c.JSON`。
- 错误交给 `httpx.Fail`（或 `c.Error`）统一写信封，不要自己拼 JSON。面向用户的文案是中文，页面原样显示。
- 不直接写响应由 forbidigo 钉住（`c.JSON` 家族、`c.String`、`c.Data`、`c.Status`、`c.AbortWith*`、`c.Redirect`、`c.File*`、`gin.H`、`c.Writer.Write*`、`http.Error` / `NotFound` / `ServeContent` / `ServeFile` / `Redirect`）。非 JSON 出口按文件放行，白名单在 `panel/tools/depguardgen` 模板的 `exclusions.rules`：httpx、webapp、`realtime/sse.go`、幂等的 `recorder.go`、`robots.go`、订阅的 `subscribe.go` / `probe_frame.go`、`pdnd_dist.go`、identity / giftcard / audit 的 `csv.go`、支付的 `ack.go`。新的非 JSON 出口把写响应的那几行抽到同包单独文件再加进白名单，不用 `//nolint`。经 `io.Writer` 接口写正文（`csv.NewWriter(c.Writer)`、幂等重放的 `Serve(c.Writer)`）不在检查范围内，评审时看。
- 引擎关了 `RedirectTrailingSlash`：后台在 nginx 前缀后面，gin 的跳转不带前缀会跳到用户端；多一个尾斜杠就是 404。

## 幂等
- `panel/internal/module/idempotency/handler/middleware.go` 的 `Middleware(scope)`：按 `Idempotency-Key` 认领；业务在同一事务里已调 `service.Complete*` 时中间件不再写库，否则按录下的响应完成或释放（非 2xx 释放，同键重试会重新执行）。
- 需要与业务同事务完成的写（下单、续费、换套餐、充值、流量包、工单等）在 service 事务里完成认领；不要在事务外补写。
- 每条幂等路由用自己的 scope 名，只有同一动作的别名路由才共享，否则同一个键在两边会被当成重放。

## 限流
- `panel/internal/pkg/ratelimit`：缺省 GCRA（`PerMinute` / `PerWindow`）；产品写死的严格上限（如「每天 5 次」）用 `FixedWindow` 或 `Cooldown`。Redis 故障时普通规则放行，`StrictMode()` 的规则拒绝（注册、找回密码这类用它）。
- 中间件 `Limiter.Middleware(dims...)` 按声明顺序判，首个超限即停：「间隔」要声明在「总次数」前面。按 IP 的键用 `ByIP` / `ByIPPrefix` / `ByRoute`，不要拿原始路径做键。

- 接口、DTO 与错误的写法另见 `docs/style/go.md` 第 3、4 节。
