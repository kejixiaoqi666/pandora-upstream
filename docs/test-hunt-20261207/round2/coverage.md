# 002 Pandora 第二轮深挖测试矩阵与路由覆盖

- **基线 / 分支**: `4faea1dcb` → `agy/002-deep-hunt`（`HEAD` `341d23032`）
- **状态口径**: `已测通过` / `发现并修复（问题编号）` / `不适用（理由）` / `未运行（理由）`

---

## Block 1：资金并发与四渠道网关

执行测试：`TestRefundArrivingBeforeSuccessDoesNotSettleOrder`、`TestConcurrentRefundAndSuccessSerializeByPaymentKey`、`TestMoneyDeepHuntFourProviders`、`TestMoneyDeepHuntBalanceAndCancelConcurrency`、`TestMoneyDeepHuntGiftCardPromoCommissionConcurrency`（`logs/b1-money.log`）

| 场景 / 攻击面 | `epay` | `btcpay` | `coinbase` | `coinpayments` | 结论 |
|---|---|---|---|---|---|
| 签名错误 / 伪造签名拒收 | 已测通过 | 已测通过 | 已测通过 | 已测通过 | 均回 401/拒收，不落有效收款、不改订单 |
| 网关回传金额不符 | 已测通过 | 已测通过 | 已测通过 | 已测通过 | 均隔离/拒绝，不入账不开通订阅 |
| 网关回传币种不符（USD vs CNY） | 已测通过 | 已测通过 | 已测通过 | 已测通过 | 拒收并保留待付/隔离口径 |
| BTCPay `PaidPartial` 部分付款 | 不适用（渠道特有） | 已测通过 | 不适用（渠道特有） | 不适用（渠道特有） | 标记 `PaidPartial` 不开通权益 |
| 6–8 并发重复成功回调幂等去重 | 已测通过 | 已测通过 | 已测通过 | 已测通过 | 仅 1 笔结算，账本借贷平衡 |
| `payment.refunded` 先于/并发于延迟 `payment.succeeded` | **发现并修复（问题 1）** | **发现并修复（问题 1）** | **发现并修复（问题 1）** | **发现并修复（问题 1）** | `recordPaymentTx` 查 `HasVerifiedEventType`，拦截滞后成功并落审计/告警 |
| 8 并发同用户余额支付同一金额防双花 | — | — | — | — | 已测通过（余额不负，借贷平衡） |
| 8 轮订单取消 vs `epay` 支付竞态 | — | — | — | — | 已测通过（未产生多份有效订阅且余额/账本平衡） |
| 8 用户并发抢兑同一礼品卡 | — | — | — | — | 已测通过（仅 1 人成功兑换，其余失败） |
| 8 用户并发抢 `max_redemptions=2` 优惠码 + 取消释放重抢 | — | — | — | — | 已测通过（使用上限严格 <= 2，释放后可再抢且总数不越界） |
| 并发提现 (`withdrawals`) vs 佣金转余额 (`commission/transfer`) 抢 `400` 分 | — | — | — | — | 已测通过（合计扣减 <= `400` 分，余额不为负，`assertLedgerBalanced` 通过） |

---

## Block 2：真实跨租户越权（IDOR）与全用户端 130 路由矩阵

执行测试：`TestPublicRoutesAndIDORDeepHunt`（`panel/internal/app/idor_deep_hunt_pg_test.go`），运行日志 `logs/b2-idor.log`，由运行态 `s.pub.Routes()` 直接生成的完整 130 路由表见 [b2-public-routes.txt](file://<reports>/logs/b2-public-routes.txt)（44 条 `IDOR_CHECKED` + 44 条 `SELF_SCOPED` + 42 条 `PUBLIC_NON_OWNED` = 130）。

| 路由类别 | 数量 | 代表接口与攻击测试 | 状态 |
|---|---|---|---|
| 订单与支付读写/操作 | 6 | 攻击者 B（亦为有效分销商）带受害者 A 的真实订单 ID 调 `GET /v1/orders/:id`、`POST /pay`、`/cancel`、`/query`、`POST /v1/me/node-orders`、`POST /v1/me/checkout/quote` | 已测通过（全拒且 A 订单/状态未变） |
| 订阅、流量与节点授权 | 13 | B 用 A 的 `subID`/`grantID` 调 `PATCH /v1/me/subscriptions/:id`、`/nodes`、`/usage`、`/renew`、`/change-plan`、`/stack`、`/traffic-reset`、`/boost`、`/rotate`、`/link-copied`、`/node-grants/:id/bind`、礼品卡 `choice.subscription_id`、`/:prefix/:token` 随机令牌防猜 | 已测通过 |
| 工单、附件与订单关联劫持 | 6 | B 用 A 的 `ticketID`/`attachmentID`/`orderID` 读详单、下载附件、回复、关单、撤回、建工单冒填他人 `order_id` 或 `attachment_ids`（含未挂载与已挂载附件） | 已测通过 |
| 分销商跨租户隔离（含子订阅链接 & ID） | 9 | B（自身为激活分销商）持 A 名下分销账号/订阅的真实 ID 与订阅链接调 `/detail`、`/usage`、`/destroy-preview`、`/destroy`、`/password`、`/rotate`、`/sessions/revoke`、`/renew`（同时试按 ID 与按链接越权） | 已测通过 |
| 会话、站内信与列表筛选注入 | 7 | B 删 A 的 `DELETE /v1/me/sessions/:id`；调 `POST /v1/me/notifications/:id/read` 后查库验证 A 通知 `read_at IS NULL` 保留；列表接口带 `?user_id=<uidA>` 与 `?q=<subToken>` 测试 `orders`、`subscriptions`、`gift-cards`、`legacy-orders`、`reseller/subscriptions` | 已测通过 |
| 自身作用域接口（`SELF_SCOPED`） | 44 | 仅从 JWT Claims 取 `p.UserID`，不接收他人资源 ID 参数（如 `/v1/me`、`/v1/me/balance`、`/v1/me/password` 等） | 已测通过（代码+路由签字核对） |
| 公开/签名/基础设施端点（`PUBLIC_NON_OWNED`） | 42 | `/healthz`、`/readyz`、`/v1/plans`、`/v1/webhooks/*`（验签）、`/pdnd/*` 等无用户归属数据 | 已测通过（公开属性或 Block 1/4 验签覆盖） |

---

## Block 3：后台角色边界与全后台 399 路由矩阵

执行测试：`TestAdminRoutesBoundaryAndPrivilegeDeepHunt`（`panel/internal/app/admin_boundary_deep_hunt_pg_test.go`），运行日志 `logs/b3-rbac.log`，完整 399 路由明细见 [b3-admin-routes.txt](file://<reports>/logs/b3-admin-routes.txt)。

### 1. 角色模型与权限边界核查

| 角色 / 身份 | 能力说明 | 跨角越权核查结果 |
|---|---|---|
| 匿名未认证调用者 | 无 JWT 或无效 Authorization 头 | 已测通过（全部 384 条需鉴权后台路由均回 `401`） |
| 普通登录用户 (`AudiencePublic`) | 仅持用户端 JWT（或企图用于后台 `/v1/*`） | 已测通过（全 384 条后台路由 `401`；后台 `/v1/auth/login` 拒绝非管理员登录） |
| 活跃分销商 (`AudiencePublic` + Reseller) | 用户端有效分销商角色，企图越权后台操作 | 已测通过（全 384 条后台路由 `401`） |
| 子管理员（RBAC 分级角色） | 一手源码确认 `panel/internal/module/access/` 为节点连接留证模块（`access_v1`/`audit_v1`），后台只有单一平面 `is_admin` 布尔身份，无子管理员分组及 HTTP 赋权接口（赋/撤管理员仅 CLI `pandora admin grant/revoke`） | 不适用（架构设计为单层超管，无多级子管理员路由清单；已补充验证 `RevokeAdmin` 吊销与只读熔断） |
| 被撤权管理员（`RevokeAdmin` 后） | 原有效管理员 JWT 在服务端被 `RevokeAdmin` 吊销 | 已测通过（`/v1/me`、`/v1/settings/site`、`/v1/users/bulk/export`、`/v1/payment-providers` 等敏感接口立即回 `401`） |
| 后台只读开关关闭（`admin.writes = false`） | 运营紧急止损模式 | 已测通过（写请求回 `503`，只读 GET 维持 `200`） |

### 2. 全后台路由覆盖统计（共 399 条 `s.adm.Routes()`）

| 分类 | 数量 | 明细文件与判定 |
|---|---|---|
| `GUARDED_401`（含设置/账本/导出用户/支付渠道/用户管理/工单/风控/审计等全部后台接口） | 384 | 已测通过（对匿名、普通用户、分销商 3 类主体逐条实发 HTTP 请求全部返回 `401`，见 `logs/b3-admin-routes.txt`） |
| `EXEMPT_PUBLIC_OR_AUTH`（静态壳、探活、管理员登录/2FA/刷新/登出） | 15 | 已测通过（`GET/HEAD /`、`GET/HEAD /assets/*filepath`、`GET/HEAD /healthz`、`GET/HEAD /readyz`、`GET/HEAD /robots.txt`、`POST /v1/auth/login`、`/v1/auth/login/second-factor`、`/v1/auth/refresh`、`/v1/auth/logout` 等公开/换票入口） |

---

## Block 4：节点通道 gRPC（真实 mTLS 1.3 TCP）与 HTTP 分布

执行测试：`TestNodeChannelSecurityDeepHunt`（`panel/internal/app/node_channel_deep_hunt_pg_test.go`），运行日志 `logs/b4-node.log`

| 攻击面 / 测试项 | 测试方法与结果 | 状态 |
|---|---|---|
| 无客户端证书直接连 `ControlService.Session` | 仅配服务端 CA 的 TLS 1.3 gRPC 客户端直连被拒（`Unauthenticated`） | 已测通过 |
| 未知 / 过期 / 已消费的引导令牌重放接入 (`Enroll`) | 分别实发 `Enroll`，均返回统一中性 `PermissionDenied` | 已测通过 |
| 同一 `request_id` 更换客户端公钥 CSR 重试 | 拒绝覆盖既有签名记录，返回错误 | 已测通过 |
| 节点 A 跨池读取（B 池独享用户不泄露到 A 节点名单） | 真实建流收 `UsersFull` 并比对：A 节点含 `uidA` 不含 `uidB`，B 节点含 `uidB` 不含 `uidA` | 已测通过 |
| 流量回执伪造：冒用别服 `NodeB` / `UID <= 0` / 非法跨池 `UID` | 上报被服务忽略或过滤，不入 `uidB` 也不错计库表 | 已测通过 |
| 流量回执超限：单条 `31GB` 与拆分 `20GB + 20GB`（> `30GB` 单次上限） | 触发单次上报截断/拦截，节点及用户不按 `40GB` 入账 | 已测通过 |
| 同 `report_id` 重复与篡改负载重放 | 按幂等键去重，只计一次原值 | 已测通过 |
| 吊销节点身份 (`RevokeIdentity`) 后长连接与重连 | 活跃 `Session` 双向流被立即服务端关闭，后续重连返回 `PermissionDenied` 与 trailer `x-pandora-reenroll=required` | 已测通过 |
| 节点 HTTP 分发 (`/pdnd/bin/..` 目录穿越与 `/pdnd/install.sh` 密钥检测) | 路径穿越回 `404`；安装脚本正文不含管理员 JWT、主密钥等秘密 | 已测通过 |

---

## Block 5：认证限流、令牌失效、常量时间与防枚举

执行测试：`TestAuthDeepHuntRateLimitsResetAndEnumeration`（`panel/internal/app/auth_deep_hunt_pg_test.go`），运行日志 `logs/b5-auth.log`；源码核对 `auth/service/*` 与 `identity/service/*`

| 检核点 | 验证手段与实测结果 | 状态 |
|---|---|---|
| 登录单 IP 限流与跨 IP 账号锁定 | 单 IP 达 `AuthPerMin` 阈值回 `429`；跨 10 个不同 `/24` IP 错密 10 次后第 11 次即使给真密码也回 `429` | 已测通过 |
| 2FA 二步 challenge 限次 & 改密旧口令限次 | 二步动态码连错 5 次第 6 次作废回 `401`；`/v1/me/password` 错旧密码 5 次第 6 次回 `429` | 已测通过 |
| 找回密码同邮箱限流、过期、错码耗尽、单次消费与旧会话失效 | 第 4 次 `/password-reset/start` 回 `429`；过期/6 次错码后真码均拒；重置成功后重放失败且旧 `access_token` 与 `refresh` cookie 立即回 `401` | 已测通过 |
| 跨站 CSRF (`Origin` 头) 防护 | 携跨站 `Origin` 调登录被 `http.CrossOriginProtection` 拦下（`403`） | 已测通过 |
| 常量时间比较 | 一手检查 `subtle.ConstantTimeCompare` 用于 refresh secret、验证码哈希、TOTP、Argon2id PHC 验证 | 已测通过（静态+单测） |
| 生产模式登录 / 找回 / 注册防枚举（响应字节 + 耗时对齐） | 存在 vs 不存在邮箱：登录去 `request_id` 响应字节全等，中位耗时 `1.167s` vs `1.278s`；`password-reset/start` 无 `dev_code`（`304.5ms` vs `304.1ms`）；`register/start` 无 `dev_code`（`304.8ms` vs `303.0ms`） | 已测通过 |

---

## Block 6：日志与审计脱敏核查

执行过程：独立端口 `19xxx` + 独立库 `pandora_agy2_e2e` 跑完 `e2e.sh` + `node_smoke_e2e.sh`（10 用户 / 2 服 / 2 轮），并扫全仓库日志/审计点（`logs/b6-logs.log`）

| 扫描对象 | 核查内容与结果 | 状态 |
|---|---|---|
| `serve.log`（736 行）与 `worker.log`（333 行） | `0` 条 5xx、`0` 条 ERROR；用当次生成的 `ADMIN_PASS`、10 份订阅 `token_prefix`/`token_hash`、`eyJhbGciOi`、`pandora_bt_`、JWT 密钥、`secrets.master_key`、`/sub/` 完整路径、`dev_code` 逐一 `grep -F`，全部 `0` 命中 | 已测通过 |
| HTTP 访问日志路径脱敏 | `httpx/middleware.go:62` `AccessLog` 只记 `c.FullPath()`（路由模板，如 `/:prefix/:token`），不记原始 URL 路径与查询串 | 已测通过 |
| 全局 `zap` 脱敏核心与出站 HTTP/TG 脱敏 | `pkg/log/redact.go` (`NewRedactingCore` 替换 `password`/`secret`/`token`/`cookie`/`otp` 等键为 `[REDACTED]`)；`payment/provider/*`、`webhook/guard.go`、`settings/site_url.go`、`node/ip_lists.go` 使用 `plog.StripURL`；`notify/service/telegram_api.go` 使用 `wrapConnErr` 替换 `botToken` 为 `***` | 已测通过 |
| `audit_events` 表结构与写入点 | 全仓扫描 `audit.Write`，`data` 字段未写入密码、订阅明文令牌、支付私钥或验证码 | 已测通过 |

---

## Block 7：前端 XSS 静态追踪与后端净化验证

扫描日志：`logs/b7-xss.log`

| 追踪维度 / 输入字段 | 代码路径与渲染机制 | 状态 |
|---|---|---|
| `innerHTML` / `outerHTML` / `document.write` / `eval` / `new Function` | `panel/frontend/src/` 全仓搜出 0 个运行期 DOM HTML 注入与 `eval`（仅 `core/api.ts` 注释禁用 zod JIT） | 已测通过 |
| Markdown / RichText / 帮助中心正文 | 无 `marked`/`react-markdown`；`ui/RichText.tsx` (`richTextParse.ts`) 与 `customer/screens/help/model.ts` (`articleBlocks`) 仅解析成纯 React 文本节点 | 已测通过 |
| 仅有的 2 处 `dangerouslySetInnerHTML` | `customer/AuthPage.tsx:118` (`customer.login.notice`) 与 `customer/screens/common/Blocks.tsx:11` (`Slot`)；全部消费后端 `appearance/service/sanitize.go` 白名单 `SanitizeHTML` 输出，且前端 `webapp.go` 下发严格 CSP (`script-src 'self'; style-src 'self'; base-uri 'none'; frame-ancestors 'none'`) | 已测通过（静态追踪 + 后端 `appearance/service` & `webapp` & `tglink` 单测全过） |
| 工单正文 / 公告 / 站点设置 / 节点名 / 套餐描述 | 均通过 React JSX 默认文本转义或 `html/template`（`webapp/home_render.go`）与 `html.EscapeString`（`webapp/index_meta.go`）渲染 | 已测通过 |
| 动态 `href` 与 `target="_blank"` | `import/model.ts` 使用 `httpsOnly`；后台 `tglink.Normalize` 只收 `https://t.me/` / `telegram.me/`；支付跳转在 `btcpay`/`coinbase`/`coinpayments`/`epay` 均校验 `https`/`http`+非空 Host；外链 `target="_blank"` 带 `rel="noopener noreferrer"`（`admin/Sidebar.tsx:199` 跳同源用户端带 `rel="noopener"`）；插槽 `<a>` 由 `sanitize.go:248` 强制补齐 `rel="noopener noreferrer"` | 已测通过 |
| `panel/frontend` Vitest 用例集 | 工作树与本地均无 `node_modules`，按规程未联网安装 | **未运行（工作树及本地无 `node_modules`）** |

---

## Block 8：`order/service` 死锁回归定位与 20 次连跑验证

执行日志：`logs/b8-deadlock-before.log`、`logs/b8-deadlock-after.log`

| 检查项 | 覆盖测试 | 结果 | 状态 |
|---|---|---|---|
| 生产锁序核查 (`DeleteServer` vs `RecordBeat` / `UpdateNodeSpec`) | `servers.go:399`、`nodes.go:441` | 确认 `DeleteServer` 按 `servers -> nodes(ORDER BY id)` 同心跳，仅与改端口反序冲突时正确重试 3 次回 409 | 已测通过 |
| 夹具双边 `deadlock_timeout` 竞争根因修复 | `TestServerDeleteVsHeartbeatNoDeadlockPG`、`TestServerDeleteRetriesDeadlockPG`、`TestServerDeleteRetryExhaustedConflictPG` | 修复 `deleteServerAsVictim` 持锁方会话 `deadlock_timeout = 5s`（非超级用户跳过）+ 150ms 错峰，`-race -count=20` **20/20** 全过，且全仓 `-p 4` 与 `-race -p 4` 均 0 失败 | **已测通过（修复问题 2）** |
