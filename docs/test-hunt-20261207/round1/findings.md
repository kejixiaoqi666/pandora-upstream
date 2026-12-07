# Section B & C 缺陷与安全审计清单

- **审计对象**: Pandora `v2026.12.15`（基线 `1293572d5` → 分支 `agy/001-test-hunt`）
- **日志证据目录**: `<reports>/logs/`

---

## 问题 1：Webhook URL SSRF 守卫可通过带 Zone-ID 的 IPv6（及 `64:ff9b::` 等前缀）绕过

- **严重度**：中（安全 / SSRF，需管理后台权限填写 URL）
- **位置**：`panel/internal/module/webhook/service/guard.go`（修复前 `checkIP` 与 `netip.ParseAddr` 处理路径）
- **未登录用户能否利用**：不能（需管理后台配置 Webhook URL 权限；旧逻辑已拦 `::` 与 `fe80`，主要绕过带 zone 的 `64:ff9b::7f00:1%lo0` 等地址）。
- **复现步骤 / 测试名**：
  - 构造 `http://[64:ff9b::7f00:1%lo0]/`、`http://[::%lo0]/`、`http://[fe80::1%en0]/`。
  - 回归单测：`TestWebhookGuardRejectsZonedIPv6`（新增于 `panel/internal/module/webhook/service/guard_test.go`），修复前失败、修复后通过。
- **影响**：具备后台配置权的操作者可借带 zone 的 `64:ff9b::` 等特殊 IPv6 绕过内网地址校验，发起 SSRF。
- **状态**：**已修**（提交 `c65b18b06`）—— 统一委托 `panel/internal/pkg/safehttp` 守卫并显式拒绝带 zone 的 IPv6。

---

## 问题 2：`pdnd` 三处 TLS Pin 校验在 TLS 1.3 会话复用下未复验指纹（CWE-295）

- **严重度**：低（加固 / TLS 会话复用复验，静态扫描 `gosec G123`）
- **位置**：
  - `pdnd/outbound/hy3_config.go:91`（静态扫描 `gosec G123`）
  - `pdnd/outbound/fraw.go:198`（静态扫描 `gosec G123`）
  - `pdnd/cmd/pandora-hy3-probe/main.go:121`（静态扫描 `gosec G123`）
- **未登录用户能否利用**：仅在客户端已持有同一合法服务端先前签发的 TLS 1.3 会话票据（PSK）场景下会话复用路径跳过 `VerifyPeerCertificate`；中间人换用无票据证书无法完成握手，属防御加固项。
- **复现步骤 / 测试名**：
  - 本地验证 TLS 1.3 会话复用回调行为：`TestHy3ConfigPinVerifiesResumedSession`（`pdnd/outbound/pin_resumption_test.go`），持有原票据恢复切换证书后，原写法因跳过 `VerifyPeerCertificate` 未再次核对证书钉扎。
- **影响**：带证书指纹钉扎（Cert Pin）的出站与探针在 TLS 会话恢复路径缺少二次指纹校验。
- **状态**：**已修**（提交 `888bf6c20`）—— 改用 `VerifyConnection` 钩子并对自定义钉扎配置设置 `SessionTicketsDisabled: true`。

---

## 问题 3：分销商开户/续费/销毁事务缺少行锁导致与后台修改配置存在 TOCTOU

- **严重度**：高（并发竞争 / 财务折扣与停用绕过）
- **位置**：`panel/internal/module/reseller/service/center.go`（`Open` / `Renew` / `Destroy`）
- **未登录用户能否利用**：不能（需先登录有效分销商账号），但已授权分销商可在并发窗口内造成越界损失。
- **复现步骤 / 测试名**：
  - 并发竞争 PG 测试：`TestResellerOpenTOCTOUWithAdminUpdate`（`panel/internal/module/reseller/service/reseller_toctou_pg_test.go`），在分销商 `Open` 与管理员 `AdminUpdateReseller`（停用或调低折扣）并发执行时，旧实现在事务外先读分销商记录导致停用后仍成功扣款开户或沿用过期高折扣。
- **影响**：管理员禁用分销商或调整折扣率的瞬间仍可按旧配置完成扣费与开卡。
- **状态**：**已修**（提交 `5e72af0e7`）—— 新增 `lockActive`（`SELECT ... FOR UPDATE`）在 `db.Tx` 内锁定分销商行并重读 `status`/`discount_bp`/`daily_limit` 及 `ResellerSettings`。

---

## 问题 4：Refresh Token 并发刷新 CAS 冲突耗尽返回 401 且前端误将 409 当作会话失效登出

- **严重度**：高（认证状态错误 / 用户掉登）
- **位置**：
  - 后端：`panel/internal/module/auth/service/session.go:154`（`Refresh`）
  - 前端：`panel/frontend/src/core/api.ts:431-434`（`refreshSessionCore`）
- **未登录用户能否利用**：否（影响持有合法 Refresh Cookie 发起并发请求的正常客户端）。
- **复现步骤 / 测试名**：
  - 后端单测：`TestRefreshCASExhaustionReturnsConflictNotUnauthorized`（`panel/internal/module/auth/service/session_refresh_test.go`）。
  - 前端单测：`src/core/api.test.ts`（`refresh 409 keeps the token and throws conflict` / `throws conflict on 409...`）。
  - 旧后端逻辑在原有 `round < 2` CAS 冲突耗尽后返回 `errSessionInvalid`（HTTP 401），导致 `auth/handler` 清理客户端合法 refresh cookie；同时前端旧逻辑在 `refreshSessionCore` 中仅放行 429、对包括 409 在内的其他 4xx 均 `return false`，会导致 `sessionLost` 仍清理令牌并触发登出。
- **影响**：多标签页同时刷新 token 碰撞超过 retry 上限时用户被踢下线。
- **状态**：**已修** —— 后端（提交 `13dcdfba4`）在第 154 行改为返回 `errs.Conflict`（409）；前端（提交 `24df58cdc`）将 409 与 429 一样抛出 `ApiError` 而不清令牌。注意：后端受 `node_modules` 私有包 401 限制无法在工作区内直跑，前端用例已在工作区外移除 `@hugeicons-pro` 的临时副本中实跑通过（67/67，见 `logs/fe-api-test.log`）。

---

## 问题 5：`pdnd/certs` HTTP-01 端口探测在 macOS 上触发 Panic

- **严重度**：中（平台缺陷 / 进程崩溃）
- **位置**：`pdnd/certs/issuer.go:182`（`checkChallengePort`）
- **未登录用户能否利用**：否（仅宿主机本地自检/单测触发）。
- **复现步骤 / 测试名**：
  - 基线测试 `TestObtainHTTP01WaitsForProcessWideChallengeLock`（见 `logs/baseline-pdnd-test.log`）：macOS 下仅对 `:port` 做监听探活未能覆盖 IPv4 loopback 占用判定，导致断言路径 panic。
- **影响**：macOS 环境运行证书申请相关并发测试崩溃。
- **状态**：**已修**（提交 `2d0b9411f`）—— 同步探测 `tcp4 127.0.0.1:<port>`。

---

## 安全扫描、Fuzz、E2E 与越权核查结论（无未修漏过项）

1. **依赖漏洞扫描（Section C.1）**：
   - `govulncheck ./...`（`panel` 与 `pdnd`）：均报告 `No vulnerabilities found.`（`logs/c1-govulncheck-panel.log`、`logs/c1-govulncheck-pdnd.log`）。
   - `npm audit --omit=dev`：因 `npm ci` 缺私有源 token 未能完成安装（见环境限制）。
2. **静态安全扫描（Section C.2）**：
   - `gosec ./...`：剔除常规 G104 后人工复核 `panel`（101 行非 G104，`logs/c2-gosec-panel-non104.txt`）与 `pdnd`（633 行非 G104，`logs/c2-gosec-pdnd-non104.txt`）。除上述已修的 3 处 `G123` 外，其余 `G115`（位掩码/字节切片定界转换）、`G401`（`epay` 网关协议要求 MD5 签名）、`G407`（SIP004 每包独立派生子密钥的定零 nonce）与 `G704`（内部域名探测）均核实为预期设计或安全上下文。
3. **Go 原生 Fuzz（Section B.1，10 个目标各跑满 10 分钟）**：
   - 覆盖 `imagesafe`（40,702,872 次）、`sub-render`（3,655,722 次）、`node-protocol`（20,879,643 次）、`node-wire`（1,532,801 次）、`url-domain`（1,932,748 次）、`sub-import`（2,538,337 次）、`hy3wire`（16,669,145 次）、`flesswire`（25,478,590 次）、`frawwire`（14,276,525 次）、`config-num`（2,176,190 次），累计约 **1.298 亿次**执行，**0 崩溃、0 死循环**（日志：`logs/fuzz10m-*.log`）。
4. **授权 / CSRF / IDOR / 并发幂等审计测试（Section B.2–B.3, C.3–C.7）**：
   - 提交 `9dd5d5c9e`（`panel/internal/app/security_audit_pg_test.go`）：验证用户 A 无法读写用户 B 的工单、附件、订单与订阅（IDOR 全部 404/403），普通 JWT 调后台接口返回 401，非分销商调用分销接口返回 403，跨站伪造 Origin 被 `CrossOriginProtection` 拒绝（403），伪造 SVG 上传 XSS 被拦截（422），8 并发幂等创建工单只落 1 单且无 race；Cookie 带 `HttpOnly` 与 `SameSite`，响应头含 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`。
5. **本地全链路 E2E（Section B.4）**：
   - 提交 `0f558b1de`（`panel/tests/agy/miniredisd` + `run_e2e.sh`，跑于 `127.0.0.1:18000/18001/18443/18379` 隔离库 `pandora_agy_e2e`）：
   - `panel/tests/e2e.sh` **64/64 通过**（注册/登录/JWT 域/套餐/订单/易支付回调 10 次幂等/复式账本配平/审计只增触发器/限流 429）。
   - `panel/tests/node_smoke_e2e.sh` + 真实 `nodesim` **30/30 通过**（引导令牌→节点注册激活→名单下发→真实订阅拉取与代理负载→流量回执入库 `node_traffic_reports` 与配额扣减一致），`serve` 与 `worker` 日志 **0 5xx、0 ERROR**（`logs/b4-e2e.log`、`logs/b4-e2e-serve.log`、`logs/b4-e2e-worker.log`）。
