# 002 Pandora 第二轮深挖问题与验证清单

- **审计对象**: Pandora `v2026.12.15`（基于 001 终态 `4faea1dcb` → 分支 `agy/002-deep-hunt`，`HEAD` `341d23032`）
- **专用库 / 端口**: `postgres://postgres@127.0.0.1:55441/pandora_agy2?sslmode=disable`；隔离 E2E 库 `pandora_agy2_e2e`、端口 `19000/19001/19443/19444/19379`
- **日志证据目录**: `<reports>/logs/`

---

## 问题 1：支付退款与滞后成功回调乱序并发导致已退款订单仍开通权益且无并发锁互斥

- **严重度**：高（资金与权益乱序 / 需持有已成交订单并触发渠道先退后重投或乱序成功回调，会造成已退款订单仍开通订阅、入账付款并结算返佣）
- **位置**：
  - `panel/internal/module/payment/repo/payments.go`（`LockPaymentKey` 调用点补齐与新增 `HasVerifiedEventType`）
  - `panel/internal/module/payment/service/record.go`（`recordPaymentTx` 拦截已见验签 `payment.refunded` 的同流水 `payment.succeeded`，并写审计事件 `payment.succeeded_after_refund` 与支付告警 `RaisePaymentAlert`）
  - `panel/frontend/src/admin/screens/security/logic.ts`（补齐审计动作 `payment.succeeded_after_refund` 前端中文标签映射，保证 `TestAuditActionsMatchFrontend` 门禁通过）
- **未登录用户能否利用**：理论上需通过渠道合法签名验证的回调（攻击者若无渠道签名密钥不能直接伪造回调，但真实网银/第三方支付网络抖动下「渠道先发 `payment.refunded` 后补发重投 `payment.succeeded`」或两者并发到达真实存在）。
- **复现步骤 / 测试名**：
  - 复现单元测试：`TestRefundArrivingBeforeSuccessDoesNotSettleOrder`、`TestConcurrentRefundAndSuccessSerializeByPaymentKey`（`panel/internal/module/payment/service/refund_before_success_pg_test.go`），修复前对同一 `(provider_id, provider_payment_id)` 先收到 `payment.refunded` 再收到 `payment.succeeded` 时，`recordPaymentTx` 只查 `PaymentByProviderRef` 而未查同流水已验签的退款事件，导致滞后 `payment.succeeded` 照常创建 `payments` 行并开通订单。
  - HTTP 端到端链路复测：`TestMoneyDeepHuntFourProviders`（`panel/internal/app/money_deep_hunt_pg_test.go`，覆盖 `epay` 先打 `TRADE_REFUND` 再打 `TRADE_SUCCESS` 后订单维持待付款/未开通、无有效订阅、`assertLedgerBalanced` 平衡），日志见 `logs/b1-money.log`。
- **影响**：渠道退款回调先于或并发于付款成功回调到达时，不再向已退款流水发放订阅或计入返佣，而是按忽略拦截并记录 `payment.succeeded_after_refund` 审计与运营告警，等待人工核对。
- **状态**：**待验收（已修，代码+单测+全套门禁已过）**（提交 `17fbfe511`、`341d23032`）。

---

## 问题 2：`TestServerDeleteRetryExhaustedConflictPG` 测试夹具在高并行下因双边等锁定时器竞争导致持锁方偶发成为死锁牺牲方

- **严重度**：低（测试工程稳定度 / 不影响生产锁顺序，但在全仓 `go test -p 4 ./...` 并行跑 PG 时偶发将持锁夹具 `hold` 误判为 `40P01` 牺牲方）
- **位置**：`panel/internal/module/order/service/node_sales_race_pg_test.go`（`deleteServerAsVictim`）
- **根因排查**：
  - 核查生产锁序：`DeleteServer`（`panel/internal/module/node/service/servers.go`）严格按 `servers` → `nodes`（`ORDER BY id FOR NO KEY UPDATE`，同 `RecordBeat`）加锁，与改节点端口/绑定（`nodes` → `servers`）反序场景下捕获 `40P01/40001` 重试 3 次后返回 409 `"服务器或名下节点正在被修改，请稍后再试"`，生产实现与预期正确，非生产锁序错误。
  - 夹具根因：`deleteServerAsVictim` 中 `waitBlockedBy(..., "FOR NO KEY UPDATE", holdPID)` 一返回即立刻让 `hold` 执行 `SELECT id FROM servers WHERE id = ? FOR UPDATE /* c2f-hold-server */`；两边默认 PG `deadlock_timeout` 均为 `1s`，入队间隔仅约 `1–20ms`。在多包并行压测 PG 时，PostgreSQL 两个后端进程的 `CheckDeadLock` 定时器发生抖动，若 `hold` 先进入死锁检测，PG 会中止当前检测进程 `hold`（触发 `第 1 轮持锁的事务成了死锁的牺牲方（应是删服务器）：ERROR: deadlock detected (SQLSTATE 40P01)`）。
- **复现与验证测试名**：
  - `TestServerDeleteVsHeartbeatNoDeadlockPG`、`TestServerDeleteRetriesDeadlockPG`、`TestServerDeleteRetryExhaustedConflictPG`（`panel/internal/module/order/service/node_sales_race_pg_test.go`）。
- **状态**：**待验收（已修）**（提交 `c458a7387`）—— 新增 `setLongDeadlockTimeout`（超级用户测试库下在持锁会话设置 `SET LOCAL deadlock_timeout = '5s'`，非超级用户无权限时安全跳过）并在成环前让 `DeleteServer` 先入队 150ms。修复后实测 `-race -count=20` 连续 `20/20` 通过（耗时 `70.903s`，日志见 `logs/b8-deadlock-after.log`），全仓 `-p 4` 与 `-race -p 4` 均 0 失败。

---

## 未复现脆弱点与边界核查说明（Blocks 1–7）

以下各项经针对性攻击/并发/静态追踪后，确认现有防护生效或给出精确设计/环境观察（均附可复现用例与原始日志）：

1. **资金并发与 4 支付渠道（Block 1，`logs/b1-money.log`，提交 `b157e4633`）**：
   - `epay`、`btcpay`、`coinbase`、`coinpayments` 坏签名、金额不一致、币种不一致（USD vs CNY）、`PaidPartial` 拒收、6–8 并发重放幂等、`TRADE_REFUND` 先于 `TRADE_SUCCESS` 全部阻断。
   - 8 并发余额支付不透支、8 轮 cancel-vs-epay 竞态不双花不欠费、8 并发兑换同张礼品卡仅 1 人成功、8 人抢 `max_redemptions=2` 优惠码与取消释放重抢不超卖、并发 `withdrawals` 与 `commission/transfer` 抢 400 分可提佣金总扣款不超额，全部经 `assertLedgerBalanced()` 校验借贷平衡。
2. **用户端全路由表与跨租户越权（Block 2，`logs/b2-idor.log`、`logs/b2-public-routes.txt`，提交 `86633d7f8`）**：
   - 遍历全部 **130** 条 `s.pub.Routes()`（44 条跨租户 IDOR 靶向实测 + 44 条自Scoped + 42 条非属主公开/签名单路由），使用同样活跃的分销商 B 对受害者 A 的订单、订阅、独立节点授权、礼品卡目标订阅、会话、站内信、工单附件/订单绑定、分销客户（含 `user_id`/`q` 列表筛选注入与子订阅 links/IDs）操作均被拒或隔离（未改动 A 的任何行，包括 `notifications.read_at IS NULL`）。
3. **后台权限与全后台路由门禁（Block 3，`logs/b3-rbac.log`、`logs/b3-admin-routes.txt`，提交 `c9f4a2ead`）**：
   - 一手核对 `panel/internal/module/access/`（仅为节点接入审计 evidence，非管理员 RBAC）与 `panel/internal/module/auth/service/admins.go`：当前版本采用单层平坦 `is_admin` 管理员模型，无 HTTP 自助提权/赋权接口，赋权/撤权仅限 CLI。
   - 遍历全部 **399** 条 `s.adm.Routes()`：除 `15` 条公开基建/认证豁免路由（`/`, `/assets/*filepath`, `/healthz`, `/readyz`, `/robots.txt` 及登录/登出/刷新）外，其余 **384** 条后台路由对匿名、普通客户 token、活跃分销商 token 均返回 `401`；`RevokeAdmin` 后既有管理员 JWT 立即在 `/v1/me`、`/v1/settings/site`、`/v1/users/bulk/export`、`/v1/payment-providers` 等敏感端点回 `401`；关闭 `admin.writes` 开关阻断后台写操作（`503`）同时保留只读查询（`200`）。
4. **节点通道 mTLS 1.3 gRPC 与 HTTP（Block 4，`logs/b4-node.log`，提交 `7f8042b1d`）**：
   - 基于真实 TCP TLS 1.3 mTLS 监听器实测：无客户端证书调 `ControlService.Session` 回 `Unauthenticated`；未知/过期/已用引导令牌、`request_id` 复用意图换公钥均回 `PermissionDenied`（统一中性错码防探测）；同节点多实例分池下名单全隔离（B 节点不收到 A 池独享用户）；跨节点伪造 `NodeB` 流量、无效 `UID<=0`、跨池 `UID`、单条 `31GB` 及拆分 `20GB+20GB`（总 `40GB` > `30GB` 上限）回执、同 `report_id` 重复/篡改重放均被正确拦截/幂等去重、不错计也不多计流量；`RevokeIdentity` 后既有活跃双向流被关闭、重连带回 `PermissionDenied` 与 `x-pandora-reenroll=required`；`/pdnd/bin/..` 目录穿越回 `404`，`/pdnd/install.sh` 无明文密钥。
   - **测试观察备注**：仅在 Go 内存 `bufconn.Listener` 构造的测试连接中，`Enroll` 的 `Peer.Addr.String()` 为字面 `"bufconn"`，会在 PG `CAST(NULLIF($3::text, '') AS inet)` 触发 `22P02`；真实 TCP 网络及生产反代/直连下该字段为合法 IPv4/IPv6 或空串，未构成可利用缺陷。
5. **认证防爆破与防邮箱枚举（Block 5，`logs/b5-auth.log`，提交 `9f35788a9`）**：
   - 登录 IP 限流（429）、跨 IP 单账号 10 次失败锁定（429）、2FA 二步 challenge 错试 5 次即作废（401）、`/v1/me/password` 错旧密码 5 次锁定（429）、找回密码同邮箱 4 次限流（429）；重置码过期失效、6 次错码提前作废、成功消费后防重放且旧 `access_token` 与 `refresh` cookie 立即返回 `401`；跨站 `Origin` 触发 CSRF 拒绝（403）。
   - 生产模式实测：存在与不存在邮箱的登录失败去 `request_id` 后响应字节完全相等，中位耗时 `exists=1.167s` vs `missing=1.278s`（`dummyVerify`+`dummyBcrypt`）；`password-reset/start` 无 `dev_code`、耗时 `304.5ms` vs `304.1ms`；`register/start` 无 `dev_code`、耗时 `304.8ms` vs `303.0ms`（均过 `300ms` 垫底）。
6. **日志与审计脱敏（Block 6，`logs/b6-logs.log`）**：
   - 隔离运行完整 `e2e.sh` + `node_smoke_e2e.sh`（10 用户 2 节点 2 轮，30 项断言全过，端口 `19000/19001/19443/19444/19379`，库 `pandora_agy2_e2e`）：`serve`（736 行）与 `worker`（333 行）含 `0` 条 5xx 与 `0` 条 ERROR；全量检索当次生成的 `ADMIN_PASS`、10 份订阅 `token_prefix`/`token_hash`、`eyJhbGciOi` JWT 前缀、`pandora_bt_` 引导令牌前缀、JWT signing secrets、`master_key`、`/sub/` 完整路径、`dev_code`，命中均为 `0`。
   - 静态复核 `httpx/middleware.go`（`AccessLog` 仅记 `c.FullPath()` 路由模板）、`pkg/log/redact.go`（`NewRedactingCore` 自动替敏为 `[REDACTED]`）与所有出站 HTTP/Telegram 错误脱敏（`plog.StripURL` 与 `telegramClient.wrapConnErr`）。
7. **前端 XSS 与安全渲染追踪（Block 7，`logs/b7-xss.log`）**：
   - `panel/frontend/src/` 全量搜索确认无 `innerHTML` / `outerHTML` / `document.write` / `eval` / `new Function` / `marked` / `react-markdown`。仅有的 2 处 `dangerouslySetInnerHTML`（`customer/AuthPage.tsx:118` 与 `customer/screens/common/Blocks.tsx:11`）全部来自后端 `appearance/service/sanitize.go` 的白名单 HTML 净化器（禁用 `script`/`style`/`iframe`/`svg` 及事件属性、过滤登录链接与 `javascript:`/`data:image/svg+xml`、给带 `target` 的 `<a>` 强制写入 `rel="noopener noreferrer"`）。
   - 工单正文、公告、节点名、套餐描述、帮助中心均走纯 React JSX 转义或纯数据 AST 解析（`RichText`、`articleBlocks`）；`import/model.ts` 与 `tglink.Normalize` 严格限制外部链接协议。后端 `appearance/service`、`pkg/webapp`（strict CSP）与 `pkg/tglink` 单测全通过；工作树及本机均无 `node_modules`，前端 `vitest` 标为**未运行**。

---

## HEAD 最终全量门禁结果（`341d23032`）

- 改动 `.go` 文件 `gofmt -l`: `0`（仅存基线既有文件 `internal/module/reseller/service/stats.go` 未改动）
- `go vet ./...`: 0 错误
- `go run ./tools/depguardgen -check`: 通过
- `go test -p 4 -count=1 -json ./...`（`logs/head-go-test.log`）: `pass=6235 fail=0 skip=20`（`exit=0`）
- `go test -race -p 4 -count=1 -json ./...`（`logs/head-go-test-race.log`）: `pass=6235 fail=0 skip=20`（`exit=0`，其中 20 项跳过均为既定 Linux install 脚本或按需真实数据集环境变量测试）
- `pdnd`: 本轮未修改 `pdnd/` 代码，未重跑 `pdnd` 测试。
- `panel/frontend` (`vitest`): 未运行（工作树及本地均无 `node_modules`）。
