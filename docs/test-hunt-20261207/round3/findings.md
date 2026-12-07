# 003 Pandora 第三轮深挖问题与验证清单

- **审计对象**: Pandora `v2026.12.15`（基于 002 终态 `341d23032` → 分支 `agy/003-third-hunt`，`HEAD` `821aa51d8`）
- **专用库 / 端口**: `postgres://postgres@127.0.0.1:55441/pandora_agy3?sslmode=disable`（仅本机 `127.0.0.1`，不碰线上与其他测试库）
- **日志证据目录**: `<证据目录>/logs/`
- **发现与修复汇总**: 共发现 **12** 个经失败测试复现并修复的问题（高 **1** / 中 **9** / 低 **2**，全部 **待验收**；每项独立提交、先 RED 后修、`-race` 通过），另完成 Block 6 `assertDenied` 4xx 收紧（39 项跨用户越权请求均回 `404/409/422`，0 个 `5xx`）。

---

## 问题 1：分销到期清理任务并发重入导致同一挂靠账号重复注销并多写审计

- **严重度**：低（多 worker 并发重入 / 运维侧并发触发；导致同一账号重复写 `user.purged` 审计且 `rep.Purged` 计数虚增，不误删未到期账号、不影响账本平衡）
- **位置**：
  - `panel/internal/module/identity/service/reseller_accounts.go`（`PurgeResellerAccount` 改为事务内 `LockUser` 复核已删状态并返回 `(bool, error)`）
  - `panel/internal/module/reseller/service/account_admin.go`（`sweepOne` 在订阅未关闭或账号已删时返回 `purged=false`，仅真实清理时累加 `rep.Purged`）
  - `panel/internal/module/reseller/service/service.go`（接口签名同步）
- **前提与影响**：两个 worker 实例或定时调度重叠同时执行 `SweepExpiredAccounts` 时，原实现先查询待清理列表再逐条调用 `PurgeResellerAccount`；并发实例都进入清理后重复执行 `PurgeUser`、重复写入 `user.purged` 审计记录，并把单个到期账号统计成多次清理（4 并发 worker 实测返回合计 `purged=4`）。
- **复现步骤 / 测试名**：
  - 复现测试：`TestWorkerTasksDeepHuntSubscriptionResellerNotifyWebhook/DualWorkerResellerSweepExpiredAccounts`（`panel/internal/app/worker_tasks_deep_hunt_pg_test.go`）
  - 修复前日志（`logs/b1-worker-before.log`）：`expected total purged=1, got 4 (failed=0)`。
  - 修复后日志（`logs/b1-worker.log`）：4 并发 worker 合计 `purged=1, failed=0`，`user.purged` 审计记录仅 1 条，`pkg/integrity.RunIntegrity` 0 违例。
- **状态**：**待验收（已修）**（提交 `8b3ef36a2`；单测与套测提交 `c8c8570fc`）。

---

## 问题 2：`notify_scan_cursors` 更新缺少单调前移约束，并发扫描慢 worker 可回拨游标

- **严重度**：低（多 worker 并发扫到期/流量提醒触发；因通知发送仍有 `notification_events.dedupe_key` 幂等兜底，不会对同一周期重复发信，但会造成重复扫描已处理区间与位点倒退）
- **位置**：
  - `panel/internal/module/notify/repo/cursors.go`（`SetScanCursor` 的 `ON CONFLICT (name) DO UPDATE` 补 `WHERE (notify_scan_cursors.last_at, notify_scan_cursors.last_id) < (EXCLUDED.last_at, EXCLUDED.last_id)`）
- **前提与影响**：多个 worker 同时扫描同一游标名称时，执行较慢的 worker 携较早的 `(last_at, last_id)` 后写回库，原无条件 `DO UPDATE` 会把游标覆盖回更早时间点。
- **复现步骤 / 测试名**：
  - 复现测试：`TestSetScanCursorMonotonic`（`panel/internal/module/notify/repo/cursors_pg_test.go`）及 `TestWorkerTasksDeepHuntSubscriptionResellerNotifyWebhook/JobsPurgeCancelAndNotifyCursorMonotonicity`（`panel/internal/app/worker_tasks_deep_hunt_pg_test.go`）。
  - 修复前日志（`logs/b1-worker-before.log`）：`notify_scan_cursors regressed backward from (2026-12-07 15:11:14..., ...) to (2026-12-07 15:03:14..., ...)`。
  - 修复后日志（`logs/b1-worker.log`）：落后写入不再回拨游标，单调前移通过。
- **状态**：**待验收（已修）**（提交 `f80383f4b`）。

---

## 问题 3：独立节点订单结算锁序与订阅变更订单相反，并发付款触发 PostgreSQL `40P01` 死锁

- **严重度**：中（普通已登录用户对同一订阅并发支付独立节点订单与换套餐/加油包/流量重置/续费/叠加订单，或两条支付回调同时到达时，可稳定触发数据库死锁中止其中一笔付款结算；不造成资金错账但直接影响支付履约可用性）
- **位置**：
  - `panel/internal/module/order/service/settle.go`（`SettlePayment` 中 `KindNode` 分支在记账锁平台收入科目之前调用 `s.subs.LockNodePurchaseSubs`）
  - `panel/internal/module/subscription/service/node_grant_purchase.go`（新增 `LockNodePurchaseSubs`，按 `id` 升序锁定履约可能用到的订阅并写入 ctx 供 `ApplyNodePurchase` 复用，不提前锁授权行以保持与删节点退款同序）
  - `panel/internal/module/order/service/service.go`（`Subscriptions` 接口补齐 `LockNodePurchaseSubs`）
- **前提与影响**：`SettlePayment` 对 `KindRenewal`/`KindUpgrade`/`KindStack`/`KindTrafficReset`/`KindBoost` 的加锁顺序为「先锁目标订阅 → 再记账锁平台收入账本科目」；但原实现对 `KindNode` 未在记账前锁目标订阅，导致先锁平台收入科目、随后在 `ApplyNodePurchase` 再锁目标订阅，与同订阅其他订单并发结算形成 AB-BA 环路，PostgreSQL 抛出 `ERROR: deadlock detected (SQLSTATE 40P01)`。
- **复现步骤 / 测试名**：
  - 复现测试：`TestBillingAndPurgeDeepHunt/ConcurrentSubOpsChangeBoostResetNodeRenewAndExpire`（`panel/internal/app/billing_purge_deep_hunt_pg_test.go`）。
  - 修复前日志（`logs/b2-deadlock-before.log`）：`SELECT * FROM subscriptions WHERE id = $1 FOR NO KEY UPDATE ... ERROR: deadlock detected (SQLSTATE 40P01)` 与 `INSERT INTO "ledger_accounts" ... ERROR: deadlock detected (SQLSTATE 40P01)`。
  - 修复后日志（`logs/b2-billing-purge.log`）：并发换套餐、叠加、加油包、流量重置、独立节点订单、续费与到期任务连续执行无死锁，`pkg/integrity.RunIntegrity` 0 违例。
- **状态**：**待验收（已修）**（提交 `733189fca`；套测提交 `c3debd5de`）。

---

## 问题 4：`domainrole` 域名角色隔离中间件可被非规范 IPv6、多末尾点及畸形/重复 `Host` 头绕过

- **严重度**：中（未登录远程攻击者构造特殊 HTTP `Host` 头即可绕过站点/订阅/节点/支付四类域名角色隔离边界；实际利用前提为前端反代未提前拦截或规范化畸形/重复 `Host`，且各端点本身仍受鉴权约束）
- **位置**：
  - `panel/internal/pkg/domainrole/domainrole.go`（`HostOf` 改为 `netip.ParseAddr` 规范化 IPv6/IPv4-mapped IPv6 并去掉全部末尾点；新增 `isMalformedHost` 拒绝逗号/空白/连续点/畸形括号与双端口；`Middleware` 在启用角色配置时拒绝多个 `Host` 请求头）
- **前提与影响**：`domainrole.Allow` 的设计是“未知/未配置域名默认放行，已配置他类角色域名则 404 拒绝”。原实现仅做单次 `strings.TrimSuffix(..., ".")` 且未规范化 IPv6、未拦截畸形/重复 `Host`，攻击者传入 `sub.example.test..`、`[2001:0db8::1]`、`[2001:db8:0:0:0:0:0:1]:443`、`[::ffff:203.0.113.10]:443`、`sub.example.test, www.example.test`、`sub.example.test:443:80` 或多条 `Host` 头时，因匹配不到已配置集合而被误当成未知域名放行到 `/v1/auth/login` 等站内接口。
- **复现步骤 / 测试名**：
  - 复现测试：`TestDomainRoleHostBypassResistance`（`panel/internal/pkg/domainrole/domainrole_bypass_test.go`）。
  - 修复前日志（`logs/b3-domainrole-before.log`）：上述 7 类畸形/非规范 `Host` 用例全部返回 `200` 而非期望的 `404`。
  - 修复后日志（`logs/b3-domainrole.log`）：7 类绕过用例全部回 `404`，同时保留合法规范 IPv6 与本机未配置环回地址正常通行。
- **状态**：**待验收（已修）**（提交 `028b1fabf`）。

---

## 问题 5：Telegram webhook 未按 `update_id` 去重，重放旧更新可重复触发 `/unbind` 等状态变更

- **严重度**：中（按本卡分级标准，需渠道重投或持有合法 `X-Telegram-Bot-Api-Secret-Token` 配合，最高定为中；但网络超时下 Telegram 官方会重投同 `update_id` 更新）
- **位置**：
  - `panel/internal/module/notify/service/telegram.go`（`tgWebhookUpdate` 解析 `update_id`，`HandleTelegramUpdate` 通过 `notification_events` 唯一键 `tg-update:<update_id>` 原子去重）
- **前提与影响**：原 `HandleTelegramUpdate` 未解析也未记录 `update_id`。若用户先发送 `/unbind` 解绑、随后重新绑定同一账号，旧的 `/unbind` webhook 包一旦被重投或重放，会再次执行解绑流程并将新绑定静默解除；工单群回复与入群审核同理缺乏按 `update_id` 幂等保护。
- **复现步骤 / 测试名**：
  - 复现测试：`TestTelegramWebhookDeepHunt/ReplayOldUpdateIDBlocked`（`panel/internal/module/notify/service/telegram_deep_hunt_pg_test.go`）。
  - 修复前日志（`logs/b3-telegram-before.log`）：`replayed old update_id=770002 unexpectedly unbound re-bound user! ok=false err=<nil>`。
  - 修复后日志（`logs/b3-telegram.log`）：重复 `update_id` 被直接忽略，重新绑定状态保持不变；同时验证 secret 校验、伪造 `reply_to_message` 无法跨工单注入、并发绑定码抢兑仅 1 人成功。
- **状态**：**待验收（已修）**（提交 `61777db64`）。

---

## 问题 6：`pkg/dbbackup` WebDAV SSRF 防护遗漏 IPv6 过渡前缀与带 zone 地址，且删除报错泄露传输层目标信息

- **严重度**：中（需后台管理员权限配置备份目标或受控 DNS 返回非常规 IPv6 地址，按本卡标准最高定为中）
- **位置**：
  - `panel/internal/pkg/dbbackup/target.go`（`alwaysBlockedPrefixes` 补齐 `2002::/16` 6to4、`2001::/32` Teredo、`::/96` IPv4-compatible、`fec0::/10` 弃用 site-local；`allowedAddress` 先执行 `addr.WithZone("")` 去 zone 再查前缀）
  - `panel/internal/pkg/dbbackup/webdav.go`（`DialContext` 对解析地址执行 `.WithZone("")`；`delete` 失败时使用脱敏摘要错误而非透传原始 `*url.Error`）
- **前提与影响**：Go `netip.Prefix.Contains` 对带 zone 的 `netip.Addr`（如 `fd00:ec2::254%eth0`、`64:ff9b::127.0.0.1%eth0`、`fc00::1%eth0`）一律返回 `false`，导致即使开启了 `alwaysBlockedPrefixes` 也会漏放 IMDS/NAT64/ULA；同时 6to4/Teredo/IPv4-compatible/site-local 未纳入黑名单。此外 `c.delete` 失败时直接返回原始 `*url.Error`，向外泄露 `dial tcp <IP>:<port>` 及完整 URL。
- **复现步骤 / 测试名**：
  - 复现测试：`TestWebDAVSSRFBlocksIPv6TransitionAndZonedAddressesDeepHunt`、`TestWebDAVClientDoesNotFollowRedirectsOrLeakCredentialsDeepHunt`（`panel/internal/pkg/dbbackup/webdav_ssrf_deep_hunt_test.go`）。
  - 修复前日志（`logs/b4-dbbackup-before.log`）：13 组 IPv6 过渡/带 zone 地址全部 `allowedAddress = true` 且 `ParseTarget` 放行；`delete error leaked transport/target details: Delete "https://dav.example/...": dial tcp 10.9.8.7:443`。
  - 修复后日志（`logs/b4-dbbackup.log`）：全部 13 组地址在 `allowPrivate=false/true` 下均被正确阻断；重定向不跟随；报错不含凭据与传输层 IP/URL 细节。
- **状态**：**待验收（已修）**（提交 `02c292951`）。

---

## 问题 7：`pkg/dbbackup` 未拒绝含 `..` 的非规范路径，结合符号链接可逃逸受保护父目录校验

- **严重度**：中（前提：受保护备份/密钥目录内存在指向外部子目录的符号链接，且配置或 CLI 传入含 `..` 的非规范路径；可越出父目录属主与权限检查，在目录外读写密钥/备份/封存文件及放行目录外 hook）
- **位置**：
  - `panel/internal/pkg/dbbackup/config.go`（新增 `requireCleanPath` 并在 `validateSecureParent`、`VerifyLocalPair`、`LoadWebDAVRuntimeConfig`、`ReplicateTrustedCheckpoint` 强制拒绝非规范路径）
  - `panel/internal/pkg/dbbackup/checkpoint_hook.go`（`validateCheckpointHookPath` 强制规范路径）
  - `panel/internal/pkg/dbbackup/file_owner_linux.go`（`validateSecureDirectoryPath` 强制规范路径）
  - `panel/internal/pkg/dbbackup/localseal.go`（`VerifyLocalSeal` 强制规范路径，避免 `filepath.Clean` 静默折叠）
- **前提与影响**：`filepath.Dir` 在操作系统解析符号链接前按词法折叠 `..`。当调用方传入 `/safe/link_to_evil_sub/../target` 时，`filepath.Dir` 算出 `/safe` 从而通过 `validateSecureParent` 校验，但随后 `os.Open`/`os.OpenFile` 由内核先解引用 `link_to_evil_sub` 再上退一级，实际落到 `/evil/target`。
- **复现步骤 / 测试名**：
  - 复现测试：`TestPathTraversalViaSymlinkDotDotRejectedDeepHunt`、`TestArtifactPermissionsAndNoTempFilesLeftOnFailureDeepHunt`（`panel/internal/pkg/dbbackup/path_traversal_deep_hunt_test.go`）。
  - 修复前日志（`logs/b4-dbbackup-before.log`）：`readPrivateFile`、`VerifyLocalPair` 逃逸读取 `evilDir`；`SealLocalBackup` 在 `evilDir` 写出 `.seal`；`InitializeManifestSigningKey` 在 `evilDir` 写出 `manifest.seed`；`loadWebDAVRuntimeConfig` 接受目录穿越 `CheckpointReplicationHook`。
  - 修复后日志（`logs/b4-dbbackup.log`）：上述 5 条路径全部拒绝且 `evilDir` 无任何文件写入；`0600` 权限与失败不残留 `.tmp.*` 验证通过；`GOOS=linux CGO_ENABLED=0 go vet ./internal/pkg/dbbackup` 0 错误。
- **状态**：**待验收（已修）**（提交 `f3bf4e128`）。

---

## 问题 8：`pdnd/sniff` `normalizeDomain` 未拒空标签与双末尾点，允许 `127.0.0.1..` 绕过 IP 拒收并输出非规范域名

- **严重度**：中（已认证普通代理用户单次 TLS SNI / HTTP `Host` / QUIC ClientHello 即可触发；破坏 `sniff` 拒收 IP 字面量与规范化域名的不变量，向下游路由与访问日志注入残留尾点主机名）
- **位置**：
  - `pdnd/sniff/sniff.go`（`normalizeDomain` 改为拒绝含首点、空标签 `..` 或双末尾点的输入，不再用单次 `bytes.TrimSuffix(s, ".")` 放行带尾点字符串）
- **前提与影响**：原实现只裁掉一个尾点且未校验空标签，导致输入 `"127.0.0.1.."` 经裁切后变为 `"127.0.0.1."`，`netip.ParseAddr` 识别失败而被当成合法域名返回；输入 `"example.com.."` 返回 `"example.com."`、`".."` 返回 `"."`，违背 `normalizeDomain` 幂等性（`normalizeDomain(normalizeDomain(x)) != normalizeDomain(x)`）。
- **复现步骤 / 测试名**：
  - 复现测试：`TestNormalizeDomainRejectsEmptyLabelsAndDoubleTrailingDotDeepHunt`、`FuzzSniffStreamAndQUICDeepHunt`（`pdnd/sniff/deep_hunt_fuzz_test.go`）。
  - 修复前日志（`logs/b5-sniff-before.log`）：`normalizeDomain("127.0.0.1..") = "127.0.0.1."`、`normalizeDomain("example.com..") = "example.com."`、`normalizeDomain("..") = "."`，fuzz 种子 `seed#2`/`seed#3` 触发 `checkResult` 失败。
  - 修复后日志（`logs/b5-fuzz-sniff.log`）：单测 `-race` 全通过，且 `FuzzSniffStreamAndQUICDeepHunt` 持续运行 **10m11s（611.725s）、31,814,957 次执行、299 个新增有趣语料**，0 崩溃。
- **状态**：**待验收（已修）**（提交 `543c5529f`）。

---

## 问题 9：`pdnd/certs` `Manager.doIssue` 在释放互斥锁后无锁读取 `m.gen`，与并发 `Purge` 构成数据竞争

- **严重度**：中（并发运行期数据竞争；当节点签发/续期 TLS 证书同时收到面板撤销或配置清理调用 `Purge()` 时触发，`-race` 稳定检出，且可能导致已清除域名证书被回写磁盘）
- **位置**：
  - `pdnd/certs/manager.go`（`doIssue` 在持有 `m.mu` 期间捕获 `stale := m.gen != gen` 与 `issuedCert := e.cert`，避免解锁后无锁读取 `m.gen` 与 `e.cert`，并在 `stale` 时跳过 `st.saveCert`）
- **前提与影响**：原 `doIssue` 在第 507 行 `m.mu.Unlock()` 后，于第 509 行无锁比较 `m.gen == gen` 并读取 `e.cert` 落盘，与 `Purge()` 第 272 行的 `m.gen++` 发生并发读写竞争。
- **复现步骤 / 测试名**：
  - 复现测试：`TestManagerConcurrentPurgeDuringIssueNoRaceDeepHunt`（`pdnd/certs/race_deep_hunt_test.go`）。
  - 修复前日志（`logs/b5-certs-race-before.log`）：Go `-race` 报 `WARNING: DATA RACE`，`Write ... (*Manager).Purge() manager.go:272` vs `Previous read ... (*Manager).doIssue() manager.go:509`。
  - 修复后日志（`logs/b5-certs-race.log`）：`./certs` 全包 `-race` 0 竞争通过。
- **状态**：**待验收（已修）**（提交 `03de2831c`）。

---

## 问题 10：`pdnd/outbound` 私有目标拦截遗漏 IPv6 过渡、NAT64 与弃用 site-local 前缀

- **严重度**：中（普通已认证代理用户经节点发起直连请求，可利用 NAT64/6to4/Teredo/IPv4-compatible/site-local IPv6 字面量或自定义 DNS 解析记录绕过 `Direct` 私有地址出站拦截；实际到达内网需宿主机存在相应 IPv6 过渡路由）
- **位置**：
  - `pdnd/outbound/private_guard.go`（`privatePrefixes` 补齐 `::/96`、`64:ff9b::/96`、`64:ff9b:1::/48`、`2001::/32`、`2002::/16`、`fec0::/10`）
- **前提与影响**：`pdnd` 出站默认拦截私有/环回/元数据目标，但原 `privatePrefixes` 缺少上述 6 段 IPv6 过渡与局域前缀，导致客户端直连或经 DNS 解析到 `64:ff9b::127.0.0.1`、`2002:7f00:1::1`、`::7f00:1`、`fec0::1` 等地址时通过 `isPrivateAddr` 放行并进入拨号阶段。
- **复现步骤 / 测试名**：
  - 复现测试：`TestDirectBlocksIPv6TransitionAndNAT64PrivateDestinationsDeepHunt`（`pdnd/outbound/private_guard_deep_hunt_test.go`，注入 `dialer.Control` 哨兵阻断真实出网并验证是否漏过守卫）。
  - 修复前日志（`logs/b5-outbound-before.log`）：TCP/UDP 直连与 DNS 解析用例全部击穿守卫抵达 `dialer.Control`。
  - 修复后日志（`logs/b5-outbound.log`）：全部 IPv6 过渡/NAT64/site-local 及 `::ffff:127.0.0.1` 目标在拨号前被 `ErrPrivateDestinationBlocked` 拦截。
- **状态**：**待验收（已修）**（提交 `63b49a04a`）。

---

## 问题 11：`pdnd/route` 路由规则存在多末尾点、IP 字面量域名与带 zone IPv6 三类绕过

- **严重度**：高（普通已认证代理用户无需后台权限，仅通过发送 `BLOCKED.EXAMPLE.COM...` 多尾点域名，或将目标 IP 写成域名形态如 `127.0.0.1` / `[::ffff:127.0.0.1]`，即可稳定绕过节点 `block` 路由封禁策略并走默认 `direct` 出站）
- **位置**：
  - `pdnd/route/rule.go`（`normalizeDomain` 改用 `strings.TrimRight(strings.ToLower(s), ".")` 同步规整规则值与查询域名；新增 `parseDomainIP` 在 `Meta.Domain` 为 IP 字面量（含 `[...]` 与 `%zone`）时直接参与 `ip_cidr` 匹配而不依赖 `ResolveIP`；`ipSet.contains` 对待查 IP 执行 `Unmap().WithZone("")`；`matchIPs` 对 `ResolveIP` 返回值同样去除 zone）
  - `pdnd/route/ruleset.go`（构造规则时对 `Domain`/`DomainSuffix` 规则值统一做 `normalizeDomain`）
  - `pdnd/outbound/routed.go`（匹配域名目标前复用同一规范化口径）
- **前提与影响**：① 客户端提交域名形态 IP 字面量且路由未配 `ResolveIP` 时，原逻辑跳过 `ip_cidr` 导致 `127.0.0.1`/`169.254.169.254`/`[::ffff:127.0.0.1]`/`[::1%lo]` 全部放行 `direct`；② 域名规则值带尾点或请求域名带多尾点（`BLOCKED.EXAMPLE.COM...`）绕过 `domain`/`domain_suffix` 匹配；③ 带 zone 的 IPv6（`fe80::1%eth0`、`::1%lo`）在 `ipSet.contains` 中因 `Prefix.Contains` 对带 zone 地址恒返 `false` 而绕过 `ip_cidr`/`source_ip_cidr`。
- **复现步骤 / 测试名**：
  - 复现测试：`TestRouteBlockBypassMatrixDeepHunt`（`pdnd/route/bypass_deep_hunt_test.go`）。
  - 修复前日志（`logs/b5-route-before.log`）：3 组子测试共 14 条攻击用例全部返回 `"direct"` 而非 `"block"`。
  - 修复后日志（`logs/b5-route.log`）：全部 14 条绕过用例稳定命中 `"block"`，全包 `-race` 通过。
- **状态**：**待验收（已修）**（提交 `02fadfac9`）。

---

## 问题 12：`pdnd/fwhelper` root 防御规则助手未限制防御目录符号链接与 FIFO，存在越界读泄露、挂死与目录外写风险

- **严重度**：中（本地权限边界缺陷；前提为攻击者已先获得节点上非特权 `pandora` 账号或防御目录写权限，借 root 运行的 `defense-apply` 助手越界探测 root 文件内容、挂死防御更新通道或写穿目录外路径）
- **位置**：
  - `pdnd/fwhelper/apply.go`（参照 `pdnd/upgrade/helper_fs.go` 引入 `openDefenseRoot` 使用 `os.OpenRoot`，`readRulesFile` 使用 `Lstat` + `O_RDONLY|O_NOFOLLOW|O_NONBLOCK` + `os.SameFile` + `IsRegular` + `Nlink == 1` + 大小上限，`writeFileAtomic` 改为在 `os.Root` 内 `O_CREATE|O_EXCL|O_NOFOLLOW` 写临时文件并 `Rename`，拒绝目录本身为符号链接）
  - `pdnd/fwhelper/snapshot.go`（删除旧快照改走安全目录内操作 `removeFileSafe`）
- **前提与影响**：`defense-apply` 助手以 `root` 身份读写由非特权 `pandora` 用户属主的防御目录。原实现直接使用 `os.Open` / `os.CreateTemp` / `os.Rename`：① 将 `rules.json` 软链到仅 root 可读的机密文件时，助手跟随读取并把 JSON 解析首字符写入 `0644` 的 `status.json`（实测泄露 `invalid character 'S'`）；② 将 `rules.json` 替换为 FIFO 时助手无限阻塞挂死；③ 防御目录为符号链接时 `writeFileAtomic` 直接向目录外落盘。
- **复现步骤 / 测试名**：
  - 复现测试：`TestHelperRejectsSymlinkAndFIFORulesAndDirSymlinkDeepHunt`、`TestNftRuleInjectionRejectedDeepHunt`（`pdnd/fwhelper/security_deep_hunt_test.go`）。
  - 修复前日志（`logs/b5-fwhelper-before.log`）：`helper followed symlink and parsed secret file`、`fwhelper.Run hung opening FIFO at rules.json`、`writeFileAtomic followed symlinked parent directory`。
  - 修复后日志（`logs/b5-fwhelper.log`）：软链、FIFO、目录软链全部立即安全拒绝；同时验证 nftables 规则拼接注入矩阵全部拒绝，`GOOS=linux CGO_ENABLED=0 go vet ./fwhelper` 0 错误。
- **状态**：**待验收（已修）**（提交 `68d3059c2`）。

---

## Block 6 小修：`assertDenied` 4xx 收紧与全量越权复核

- **改动位置**：`panel/internal/app/idor_deep_hunt_pg_test.go`（提交 `b4337ccb2`）
- **变更内容**：将 `assertDenied` 及工单附件越权上传断言从「非 2xx 即通过」收紧为严格要求 `400 <= status < 500`（任何 `2xx/3xx` 或 `5xx` 均判失败）。
- **验证结果**（`logs/b6-idor-4xx.log`）：全部 **39** 项跨用户 IDOR 探测均返回 `404` / `409` / `422`（另 1 项幂等通知已读接口明确断言 `200` 且未改动受害者 `read_at IS NULL`），**0 个 `5xx`**，`-race` 全通过，无新问题。

---

## 未复现脆弱点与边界核查摘要（Blocks 1–5）

以下攻击面与并发竞态均通过真实 PG18 / 本地回环测试实证防护生效，完整逐项矩阵见 [coverage.md](file://<证据目录>/coverage.md)：

1. **Block 1（定时任务并发，`logs/b1-worker.log`）**：双 worker 并发佣金到期转可提与自动转余额不重复结算、不超转；订单超时关单 vs 支付回调 vs `mark-paid` vs 用户取消并发下状态与账本借贷平衡；订阅到期、周期配额滚动、节点授权过期、支付巡检、通知发布与 webhook 派发双 worker 并发均幂等；`pkg/jobs` 任务删除/取消边界安全；全部经 `pkg/integrity.RunIntegrity` 0 违例。
2. **Block 2（复杂计费与彻底删除，`logs/b2-billing-purge.log`）**：并发换套餐、叠加、加油包、流量重置、独立节点单与续费在修复问题 3 后金额/到期/流量/授权一致；佣金提现并消费后触发退款、节点下架退款、分销销毁时追回逻辑不导致余额变负或漏扣；`purge` 彻底删除与在途订单、有效订阅、并发下单、并发拉订阅竞争下正确拦截或隔离；每场景结束均跑 `pkg/integrity.RunIntegrity` 0 违例。
3. **Block 3（外部集成，`logs/b3-webhook.log`、`logs/b3-app.log`）**：插件 webhook 重定向到内网/元数据地址不跟随、`DialContext` 防 DNS 重绑定拦截全部非公网段且不泄露目标 IP、超大响应体受限截断；DoH 停用/到期/封禁用户令牌立拒、畸形与超大 DNS 报文返回 `400`/`413`；`security` guard 忽略伪造 `X-Forwarded-For`/`CF-Connecting-IP` 头，不能借伪造头误封正常用户。
4. **Block 4（CSV 导出，`logs/b4-csv-export.log`）**：6 类导出（`users.csv`、`generated-users.csv`、`access-log.csv`、`audit-*.csv`、`gift-codes-*.csv`、`gift-codes-report-*.csv`）均覆盖 `= + - @ \t \r` 开头字段防公式注入、UTF-8 BOM、`Cache-Control: no-store`、一次性批次导出二次 `409`、分页上限钳制与普通用户 `401` 拒访；代码核对均走流式写出（`ops_access_export.go` 存在大偏移量 `OFFSET` 性能热点，属性能优化范畴，另记于待审提议 `提议-004-perf-footprint.md`，不计入本轮安全问题）。
5. **Block 5（`pdnd` 其余面，`logs/b5-upgrade-core.log`、`logs/b5-panels-tenants.log`、`logs/b5-multipanel.log`、`logs/b5-access.log`）**：`upgrade` Ed25519 验签/SHA-256/`serial` 防降级/路径穿越与符号链接拒收/中断续做与自动回滚全通过（`ParseManifest` 的 `art.File` 仅由 panel 精确白名单校验，`Agent`/`Helper` 落盘均用固定文件名 `next.bin`）；`panels`/`tenants`/多面板共用内核记账与吊销隔离及 `access` 本地留证切分、封存、游标单调前移均 `-race` 通过。

---

## HEAD 最终全量门禁结果（`821aa51d8`）

- 改动 `.go` 文件 `gofmt -l`: `0`
- `panel`:
  - `go vet ./...`: `0` 错误；`GOOS=linux CGO_ENABLED=0 go vet ./internal/pkg/dbbackup`: `0` 错误
  - `go run ./tools/depguardgen -check`: 通过
  - `go test -p 4 -count=1 -json ./...`（`logs/head-panel-test.log`）: 顶层 `4523 通过 / 0 失败 / 19 跳过`（含子测试 `6287 通过 / 0 失败 / 20 跳过`，`exit=0`；相较 002 基线 `4510/0/19` 新增 13 个顶层测试）
  - `go test -race -p 4 -count=1 -json ./...`（`logs/head-panel-race.log`）: 顶层 `4523 通过 / 0 失败 / 19 跳过`（含子测试 `6287 通过 / 0 失败 / 20 跳过`，**0 数据竞争**，`exit=0`）
- `pdnd`:
  - `go vet ./...`: `0` 错误；`GOOS=linux CGO_ENABLED=0 go vet ./...`: `0` 错误
  - `go test -p 4 -count=1 -json ./...`（`logs/head-pdnd-test.log`）: 顶层 `1910 通过 / 16 失败 / 19 跳过`（含子测试 `3132 通过 / 19 失败 / 19 跳过`）
  - `go test -race -timeout 25m -p 4 -count=1 -json ./...`（`logs/head-pdnd-race.log`）: 顶层 `1898 通过 / 16 失败 / 28 跳过`（含子测试 `3109 通过 / 19 失败 / 28 跳过`，**0 数据竞争**）
  - 上述 16 项顶层失败（`core` 1 项、`outbound` 2 项、`kernel` 13 项）与任务卡允许的 macOS 环回（`127.0.0.2`/`127.0.0.3`）及 UDP（`0.0.0.0` / `TestServeUOTFrames`）基线限制一一对应，所有新增与修改包（`sniff`/`certs`/`outbound` 新增/`route`/`fwhelper`/`upgrade`/`panels`/`tenants`/`access`/`node`）均 0 失败。
- Fuzz 门禁：
  - `FuzzSniffStreamAndQUICDeepHunt`（`logs/b5-fuzz-sniff.log`）: 运行 `10m11s`（`611.725s`），`31,814,957` 次执行，新增有趣语料 `299`（总 `305`），`PASS` / `0` 崩溃。
- 说明：`821aa51d8` 为全量串联复跑 `internal/app` 时发现 `SecurityGuardIgnoresForgedXFFAndCFHeaders` 受前置用例 `TRUNCATE users CASCADE` 清空 `guard_settings` 影响所补的测试隔离修复（改为 UPSERT 并在 `t.Cleanup` 恢复默认配置）。

> 验收方（2026-12-08）改记的严重度以此为准：问题 11 高→中；问题 4、5、7、8、9、10 中→低。最终合计中 4、低 8、无高。问题 11 写的函数名以提交 02fadfac9 的代码为准。
