# 003 Pandora 第三轮深挖测试矩阵与攻击清单

- **基线 / 分支**: `341d23032` → `agy/003-third-hunt`（`HEAD` `821aa51d8`）
- **专用库 / 网络**: `postgres://postgres@127.0.0.1:55441/pandora_agy3?sslmode=disable`；全部测试仅打 `127.0.0.1`
- **状态列严格枚举**: `已测通过` / `发现问题（编号）` / `不适用（理由）` / `macOS 未运行`

---

## Block 1：Worker 定时任务并发重入

证据日志：`logs/b1-worker-before.log`、`logs/b1-worker.log`；测试文件：`panel/internal/app/worker_tasks_deep_hunt_pg_test.go`、`panel/internal/module/notify/repo/cursors_pg_test.go`

| 模块 / 定时任务 | 攻击或并发竞态场景 | 状态 | 说明 / 证据 |
|---|---|---|---|
| `commission` 任务 | 双 worker 并发执行佣金到期转可提（`SettleMatured`）与自动转余额（`AutoTransfer`），验证不重复结算、不双倍入账 | 已测通过 | `DualWorkerCommissionSettleAndAutoTransfer`，账本与 `RunIntegrity` 0 违例（`logs/b1-worker.log`） |
| `order` 任务 | 超时关单（`ExpireDue`）与 `epay` 支付回调、`mark-paid`、用户主动取消并发竞争，含优惠码占用释放 | 已测通过 | `OrderExpireDueVsWebhookMarkPaidAndCancel`，状态与账本严格一致，`RunIntegrity` 0 违例 |
| `subscription` 任务 | 双 worker 并发执行到期收敛、周期流量配额重置与独立节点授权过期，验证不重复重置流量 | 已测通过 | `DualWorkerSubExpireRollQuotaAndGrantTraffic`，配额与授权状态幂等 |
| `payment` 任务 | 双 worker 并发执行支付巡检（`Patrol`），验证告警不重复产生、无竞态报错 | 已测通过 | `DualWorkerPaymentPatrol` |
| `reseller` 任务 | 4 并发 worker 同时执行 `SweepExpiredAccounts` 清理已到期满 30 天挂靠账号 | 发现问题（问题 1） | 修复前 `purged=4` 且写 4 条 `user.purged` 审计（`logs/b1-worker-before.log`）；提交 `8b3ef36a2` 后合计 `purged=1`、审计 1 条（`logs/b1-worker.log`） |
| `notify` 发布与告警扫描 | 双 worker 并发发布通知事件、扫到期/流量告警与 `webhook` 派发，验证无重复入箱与重复派发 | 已测通过 | `DualWorkerNotifyPublishScanAndWebhookDispatch` |
| `notify` 游标回写 | 并发扫描慢 worker 携旧 `(last_at, last_id)` 调 `SetScanCursor` 尝试回拨游标 | 发现问题（问题 2） | 修复前游标倒退（`logs/b1-worker-before.log`）；提交 `f80383f4b` 后单调前移（`TestSetScanCursorMonotonic`） |
| `pkg/jobs` 任务生命周期 | 失败重试、取消与清理任务状态机边界检查 | 已测通过 | `JobsPurgeCancelAndNotifyCursorMonotonicity` |

---

## Block 2：复杂计费与彻底删除

证据日志：`logs/b2-billing-purge-before.log`、`logs/b2-deadlock-before.log`、`logs/b2-billing-purge.log`；测试文件：`panel/internal/app/billing_purge_deep_hunt_pg_test.go`

| 场景类别 | 攻击或并发竞态场景 | 状态 | 说明 / 证据 |
|---|---|---|---|
| 同订阅复杂并发下单结算 | 对同一订阅并发执行换套餐（`KindUpgrade`）、加油包（`KindBoost`）、流量重置（`KindTrafficReset`）、独立节点订单（`KindNode`）、续费（`KindRenewal`）与到期收敛 | 发现问题（问题 3） | 修复前 `KindNode` 与同订阅变更单并发结算触发 PG `40P01` 死锁（`logs/b2-deadlock-before.log`）；提交 `733189fca` 统一「订阅 → 平台收入」锁序后无死锁，`RunIntegrity` 0 违例（`logs/b2-billing-purge.log`） |
| 一次性叠加 / 分销续费销毁拉订阅 | 一次性套餐叠加换套餐、分销订阅销毁 vs 续费 vs 拉取订阅并发竞态 | 已测通过 | `OneTimeStackChangeAndResellerDestroyRenewPullRaces`，到期时间/流量/节点授权一致，`RunIntegrity` 0 违例 |
| 佣金已提现/消费后的追回 | 佣金已提现或转余额消费后，分别触发订单退款、独立节点下架退款、分销销毁，核查余额是否变负或漏扣 | 已测通过 | `RefundWinddownDestroyAfterCommissionWithdrawnAndSpent`，余额不为负，账本与追回科目平衡，`RunIntegrity` 0 违例 |
| `purge` 彻底删除用户竞态 | 在用户持有在途待付订单、有效订阅，或并发下单、并发拉取订阅时执行 `PurgeUser` | 已测通过 | `PurgeRacesWithPendingOrdersActiveSubsCheckoutAndSubPull`，有在途/有效资产时拒删，删除后旧令牌与后续下单均拒，`RunIntegrity` 0 违例 |

---

## Block 3：外部集成与域名隔离

证据日志：`logs/b3-domainrole-before.log`、`logs/b3-domainrole.log`、`logs/b3-telegram-before.log`、`logs/b3-telegram.log`、`logs/b3-webhook.log`、`logs/b3-app.log`

| 外部集成面 | 攻击或绕过场景 | 状态 | 说明 / 证据 |
|---|---|---|---|
| Telegram webhook：secret 校验 | 缺失/错误 `X-Telegram-Bot-Api-Secret-Token` 请求 `/v1/webhooks/telegram` 与服务入口 | 已测通过 | `TelegramWebhookHTTPRejectsWithoutSecret`、`SecretHeaderChecks`（`logs/b3-app.log`、`logs/b3-telegram.log`） |
| Telegram webhook：重放攻击 | 携带合法 secret 重放旧 `update_id`（如重绑后再重放旧 `/unbind`） | 发现问题（问题 5） | 修复前重放旧 `/unbind` 解除了新绑定（`logs/b3-telegram-before.log`）；提交 `61777db64` 按 `tg-update:<update_id>` 去重后阻断（`logs/b3-telegram.log`） |
| Telegram webhook：跨工单伪造回复 | 构造伪造 `reply_to_message` 企图向他人或无关工单注入回复 | 已测通过 | `ForgedReplyToMessageCannotInjectOtherTicket`（`logs/b3-telegram.log`） |
| Telegram webhook：绑号竞争 | 多个 Telegram chat 并发抢兑同一绑定码 | 已测通过 | `ConcurrentBindCodeRedemption`，仅 1 个 chat 绑定成功（`logs/b3-telegram.log`） |
| 插件 webhook 出站：重定向 SSRF | 目标站点 302 重定向至 `127.0.0.1` 与 `169.254.169.254` 元数据地址 | 已测通过 | `RedirectToLoopbackAndMetadataNotFollowed`，客户端不跟随重定向（`logs/b3-webhook.log`） |
| 插件 webhook 出站：DNS 重绑定 | `DialContext` 解析返回环回/私网/链路本地/IPv6-ULA/IPv4-mapped/NAT64/6to4 等非公网地址 | 已测通过 | `DNSRebindingDialControlBlocksAllNonPublicWithoutIPLeak`，全阻断且报错不泄 IP（`logs/b3-webhook.log`） |
| 插件 webhook 出站：超大响应体 | 远端持续回写远超上限的响应体 | 已测通过 | `OversizedResponseBodyBounded`，读取受限截断无 OOM（`logs/b3-webhook.log`） |
| DoH：鉴权隔离与畸形/超大报文 | 已停用、已到期、被封禁用户的订阅令牌请求 `/:prefix/:token/dns-query`（GET/POST）；畸形 DNS wire 与超大请求体 | 已测通过 | `DoHAuthIsolationAndMalformedOversized`，失效令牌全拒、畸形回 400、超大回 413（`logs/b3-app.log`） |
| `domainrole` 域名角色隔离 | 端口、单/双末尾点、大小写混合、非规范 IPv6、IPv4 映射 IPv6、逗号拼接、双端口、重复 `Host` 头 | 发现问题（问题 4） | 修复前 7 类形态绕过返回 200（`logs/b3-domainrole-before.log`）；提交 `028b1fabf` 后全部回 404（`logs/b3-domainrole.log`） |
| `security` guard 请求头伪造 | 伪造 `X-Forwarded-For`、`CF-Connecting-IP`、`X-Real-IP` 触发限流/挑战，验证是否误封无辜正常用户 IP | 已测通过 | `SecurityGuardIgnoresForgedXFFAndCFHeaders`，非受信来源伪造头被忽略，正常用户不受影响（`logs/b3-app.log`） |

---

## Block 4：导出与备份

证据日志：`logs/b4-csv-export.log`、`logs/b4-dbbackup-before.log`、`logs/b4-dbbackup.log`

| 导出 / 备份面 | 攻击或核查场景 | 状态 | 说明 / 证据 |
|---|---|---|---|
| CSV 导出：`users.csv`（用户批量导出） | 含 `= + - @ \t \r` 开头字段的公式注入中和、UTF-8 BOM、`Cache-Control: no-store`、非管理员 `401` | 已测通过 | `TestCSVExportsFormulaInjectionAndBoundsDeepHunt/UsersBulkExportCSV`（`logs/b4-csv-export.log`） |
| CSV 导出：`generated-users.csv`（批量建号一次性凭据） | 公式注入中和、一次性导出二次返回 `409`、流式写出 | 已测通过 | `GeneratedUsersCSV`（`logs/b4-csv-export.log`） |
| CSV 导出：`access-log.csv`（节点访问留证） | 公式注入中和、limit 上限钳制、流式写出 | 已测通过 | `AccessLogExportCSV`（`logs/b4-csv-export.log`） |
| CSV 导出：`audit-*.csv`（审计日志） | 公式注入中和、流式写出、`no-store` | 已测通过 | `AuditExportCSV`（`logs/b4-csv-export.log`） |
| CSV 导出：`gift-codes-*.csv` & `gift-codes-report-*.csv` | 公式注入中和、批次与报表导出权限与边界 | 已测通过 | `GiftCardBatchAndReportCSV`（`logs/b4-csv-export.log`） |
| `pkg/dbbackup`：WebDAV SSRF 与凭据/报错脱敏 | 私有网段、IPv6 过渡前缀（6to4/Teredo/IPv4-compatible/site-local）、带 zone IPv6（IMDS/NAT64/ULA）、重定向不跟随、`delete` 报错脱敏 | 发现问题（问题 6） | 修复前 13 组 IPv6 过渡/带 zone 地址绕过且 `delete` 泄露 `*url.Error`（`logs/b4-dbbackup-before.log`）；提交 `02c292951` 后全阻断脱敏（`logs/b4-dbbackup.log`） |
| `pkg/dbbackup`：路径穿越（符号链接 + `..`） | `/safe/symlink_to_evil_sub/../target` 攻击 `readPrivateFile`/`VerifyLocalPair`/`SealLocalBackup`/`InitializeManifestSigningKey`/`loadWebDAVRuntimeConfig` | 发现问题（问题 7） | 修复前 5 处均越界读写 `evilDir`（`logs/b4-dbbackup-before.log`）；提交 `f3bf4e128` 强制规范路径后全拒绝（`logs/b4-dbbackup.log`） |
| `pkg/dbbackup`：文件权限位与失败残留临时文件 | 校验生成密钥、封存文件、checkpoint 均为 `0600`，`writeSecureAtomic` 失败不残留 `.tmp.*` | 已测通过 | `TestArtifactPermissionsAndNoTempFilesLeftOnFailureDeepHunt`（`logs/b4-dbbackup.log`） |
| `pkg/dbbackup`：Linux 文件属主/`O_NOFOLLOW`/checkpoint hook 执行/`flock` | `file_owner_linux.go`、`file_open_linux.go`、`checkpoint_hook_linux.go`、`manifest_lock_linux.go` 实机内核调用 | macOS 未运行 | macOS 未运行，只覆盖生成和解析逻辑；已做 `GOOS=linux CGO_ENABLED=0 go vet ./internal/pkg/dbbackup`（0 错误）与源码逐行审查 |

---

## Block 5：`pdnd` 运行面

证据日志：`logs/b5-sniff-before.log`、`logs/b5-fuzz-sniff.log`、`logs/b5-certs-race-before.log`、`logs/b5-certs-race.log`、`logs/b5-outbound-before.log`、`logs/b5-outbound.log`、`logs/b5-route-before.log`、`logs/b5-route.log`、`logs/b5-fwhelper-before.log`、`logs/b5-fwhelper.log`、`logs/b5-upgrade-core.log`、`logs/b5-panels-tenants.log`、`logs/b5-multipanel.log`、`logs/b5-access.log`

| 子系统 | 攻击或并发竞态场景 | 状态 | 说明 / 证据 |
|---|---|---|---|
| `upgrade`：验签、SHA-256、降级与回滚 | Ed25519 签名篡改/未知 key、SHA-256 不匹配、`serial` 降级与 dev 构建拦截、暂存软链/硬链/FIFO 拒收、中断续做与确认超时回滚 | 已测通过 | `./upgrade` 全量 `-race` 通过（`logs/b5-upgrade-core.log`）；`art.File` 在 `Agent`/`Helper` 均用固定名 `next.bin` 落盘，panel 侧严格白名单核对 |
| `fwhelper`：防御目录特权边界 | root 助手读写非特权防御目录时，软链 `rules.json` 读 root 文件泄露、FIFO 挂死、符号链接防御目录写穿 | 发现问题（问题 12） | 修复前 3 项全复现（`logs/b5-fwhelper-before.log`）；提交 `68d3059c2` 引入 `os.OpenRoot`/`O_NOFOLLOW`/`O_NONBLOCK`/`Nlink==1` 后全拒绝（`logs/b5-fwhelper.log`） |
| `fwhelper`：nft 规则拼接注入面 | 构造含换行、分号、引号、注释、越界端口/CIDR/协议的防御规则输入，测试校验与 nft 脚本生成 | 已测通过 | `TestNftRuleInjectionRejectedDeepHunt` 全部拒绝（`logs/b5-fwhelper.log`） |
| `fwhelper` / `netns`：真实 Linux nftables 执行 | `TestRealNft*` 等需 Linux root 内核 `nft`/netns 的实机执行用例 | macOS 未运行 | macOS 未运行，只覆盖生成和解析逻辑；已通过 `GOOS=linux CGO_ENABLED=0 go vet ./...`（0 错误）与生成/校验 `-race` 单测 |
| `outbound`：私有目标出站拦截 | `::ffff:127.0.0.1`、域名解析到内网、IPv6 过渡前缀（`::/96`、`64:ff9b::/96`、`64:ff9b:1::/48`、`2001::/32`、`2002::/16`、`fec0::/10`）TCP/UDP 直连与解析 | 发现问题（问题 10） | 修复前 6 段 IPv6 过渡/NAT64/site-local 全部击穿守卫（`logs/b5-outbound-before.log`）；提交 `63b49a04a` 后全拦截（`logs/b5-outbound.log`） |
| `route`：域名与 CIDR 封禁绕过 | IP 字面量写进域名（无解析器）、大小写与多末尾点（`BLOCKED.EXAMPLE.COM...`）、规则值尾点、带 zone IPv6（解析 IP 与来源 IP） | 发现问题（问题 11） | 修复前 14 条攻击用例全放行 `direct`（`logs/b5-route-before.log`）；提交 `02fadfac9` 后全命中 `block`（`logs/b5-route.log`） |
| `certs`：TLS 证书签发/续期与 `Purge` 并发竞态 | 签发过程中并发调用 `Purge()` 触发 `-race` 检测 | 发现问题（问题 9） | 修复前 `-race` 报 `manager.go:509` vs `manager.go:272` 数据竞争（`logs/b5-certs-race-before.log`）；提交 `03de2831c` 后 `-race` 0 竞争（`logs/b5-certs-race.log`） |
| `sniff`：协议嗅探边界与 10 分钟+ Fuzz | TLS SNI / HTTP Host / QUIC ClientHello 畸形输入、双末尾点与空标签、IP 字面量拒收、`FuzzSniffStreamAndQUICDeepHunt` 连续跑 10m11s | 发现问题（问题 8） | 修复前 `127.0.0.1..`/`example.com..` 绕过且破坏幂等（`logs/b5-sniff-before.log`）；提交 `543c5529f` 后 10m11s / 31,814,957 次 fuzz 0 崩溃（`logs/b5-fuzz-sniff.log`） |
| `panels` / `tenants` / `node` 多面板与共用内核隔离 | 多面板配置/租户隔离、同名节点同 UID 共用内核账目隔离、端口冲突不泄他面板节点 ID、单面板 Tombstone 吊销不牵连他面板、关停排空分账 | 已测通过 | `logs/b5-panels-tenants.log`、`logs/b5-multipanel.log`，全项 `-race` 通过 |
| `access`：节点访问留证本地存储与游标上报 | 按面板隔离目录、0700/0600 权限、容量上限保留旧证据记缺口、封存摘要与坏成员跳过、游标单调前移与并发写入 | 已测通过 | `logs/b5-access.log`，全包 `-race` 通过 |
| `core`：macOS 环回 `127.0.0.2` 及 UDP 平台基线限制 | `TestDialNotSelfRejectsLoopbackOrSameIP` 等依赖 Linux 环回多地址/内核特性的基线用例 | macOS 未运行 | macOS `lo0` 默认仅配 `127.0.0.1`（见 `head-pdnd-test.log` 精确失败清单，属本卡既定 macOS 基线限制，非新增/改动引入） |

---

## Block 6：小修（`assertDenied` 收紧为只认 4xx）

证据日志：`logs/b6-idor-4xx.log`；测试文件：`panel/internal/app/idor_deep_hunt_pg_test.go`（提交 `b4337ccb2`）

| 检核项 | 改动与验证范围 | 状态 | 说明 / 证据 |
|---|---|---|---|
| `assertDenied` 及工单附件越权上传断言收紧 | 将断言改为严格要求 `400 <= status < 500`（`2xx/3xx` 与 `5xx` 均直接失败） | 已测通过 | 39 项跨用户 IDOR 探测全部返回 `404`/`409`/`422`，0 个 `5xx`，另 1 项幂等通知已读单独断言 `200` 且未改动 A 数据（`logs/b6-idor-4xx.log`） |

---

## 最终 HEAD 门禁核对（`821aa51d8`）

| 门禁项 | 命令 / 范围 | 状态 | 实测结果与日志 |
|---|---|---|---|
| `gofmt -l` | `341d23032..821aa51d8` 全部改动 `.go` 文件 | 已测通过 | `0` 个未格式化文件 |
| `panel` 静态检查 | `go vet ./...` + `GOOS=linux go vet ./internal/pkg/dbbackup` + `depguardgen -check` | 已测通过 | 全部 `0` 错误 |
| `panel` 全量单测 | `go test -p 4 -count=1 -json ./...` | 已测通过 | 顶层 `4523/0/19`（含子测试 `6287/0/20`），`logs/head-panel-test.log` |
| `panel` 全量 `-race` | `go test -race -p 4 -count=1 -json ./...` | 已测通过 | 顶层 `4523/0/19`（含子测试 `6287/0/20`），`0` 数据竞争，`logs/head-panel-race.log` |
| `pdnd` 静态检查 | `go vet ./...` + `GOOS=linux go vet ./...` | 已测通过 | 全部 `0` 错误 |
| `pdnd` 全量单测 | `go test -p 4 -count=1 -json ./...` | 已测通过 | 顶层 `1910/16(macOS基线)/19`（新增与改动 0 失败），`logs/head-pdnd-test.log` |
| `pdnd` 全量 `-race` | `go test -race -timeout 25m -p 4 -count=1 -json ./...` | 已测通过 | 顶层 `1898/16(macOS基线)/28`，`0` 数据竞争（新增与改动 0 失败），`logs/head-pdnd-race.log` |
| `pdnd/sniff` 10 分钟+ Fuzz | `go test -fuzz=^FuzzSniffStreamAndQUICDeepHunt$ -fuzztime=10m10s -parallel=4 ./sniff` | 已测通过 | `10m11s`（`611.725s`），`31,814,957` 次，`299` 新增语料，`0` 崩溃，`logs/b5-fuzz-sniff.log` |
