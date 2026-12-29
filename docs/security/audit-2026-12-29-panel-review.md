# Pandora 面板全仓防御性代码审查总结报告（2026-12-29）

> **审查范围**：`panel/internal/module/**`、`panel/internal/pkg/**`、`panel/internal/app/`、`panel/db/migrations/`、`panel/frontend/src/**`、`nodeapi/`（覆盖账务/支付、认证/安全、订阅/节点、工单/内容/实时、公共基础设施、前端与 SQL/并发性能共 7 个专题方向）。  
> **审查方式**：严格只读静态源码审查与调用链核对；零业务代码改动、零线上探测、未运行压测或真实外部支付渠道联调（动态并发与真实流量指标均标为未验证）。  
> **汇总统计**：**P0 × 2 ｜ P1 × 43 ｜ P2 × 52**（本报告重点列出全部 P0 与 P1 的精确位置、根因、最小修复建议及单测口径，并附 P2 分类索引与已确认通过的安全基线）。

---

## 一、已确认通过的基线防护（避免重复排雷）

- **SQL 参数化**：动态查询、排序字段与过滤条件（`identity`、`access`、`audit`、`security`、`webhook`、`settings` 等核心仓库）均使用参数绑定与白名单映射，未发现 SQL 注入。
- **图片解析与文件净化**：`pkg/imagesafe` 已实施文件头识别、10 MiB / 20000 px / 4000 万像素限制、重编码输出及 EXIF 清理；前端两处 `dangerouslySetInnerHTML`（`Blocks.tsx`、`AuthPage.tsx`）后端均有 `x/net/html` 白名单净化。
- **资金基础防线**：支付验签失败隔离（`payment/service/record.go:118-147`）、订单结算金额复核、余额科目排序加锁（`FOR UPDATE`）与借贷平衡、礼品卡/优惠券并发核销行锁均已落地。
- **节点鉴权与生产 IP 信任链**：节点 mTLS/SPIFFE/CSR 复核、`pull.go` 恒定时间凭据比对、`SECURITY DEFINER` 函数设 `search_path` 并撤销 `PUBLIC` 权限均已核实。

---

## 二、P0 级缺陷（2 项，建议优先修复）

### 1. `PFE-01` · 前端 401 自动刷新换号未核对 JWT `sub`，旧账号在途写请求可在新账号下重放且不清空缓存
- **位置**：`panel/frontend/src/core/api.ts:535-545`、`panel/frontend/src/core/token.ts:154-164`、`panel/frontend/src/shell/runtime.tsx:55-60`
- **根因**：多标签页切换账号覆盖 refresh cookie 后，原标签页的在途请求收到 `401` 并调用 `refreshSession(token)` 拿到新账号 access token，随后直接用新 Bearer 重放旧账号的原始写请求；同时 `tokens.set()` 直接覆写而不经过 `null`，`queryClient` 缓存与前端状态不会清空。
- **最小修复**：`refreshSession` 拿到新 token 后解析并比对新旧 JWT `sub`（不一致时直接走 `sessionLost` 清空缓存并报错拒绝重放）；`tokens.set()` 检测到 `sub` 变更时强制清空 `queryClient` 与模块级单例缓存。
- **单测设计**：构造标签页 A（`sub=u1`）写请求返回 401、refresh 返回 `sub=u2` token，断言请求不再重放、`queryClient` 已清空且触发重登态。

### 2. `PPERF-01` · IP 情报库空表无负缓存且全局互斥锁包裹 DB 查询与大载荷解压解析
- **位置**：`panel/internal/module/node/service/ip_intel.go:216-260`、`panel/internal/module/node/service/ip_lists.go:212-244`
- **根因**：当 `ListIPIntelMeta` 返回空列表时 `s.intel.state` 置为 `nil`（未记录检查时间），导致每次 `ClassifySource` 均穿透到 DB 串行发起 4 条 SQL；且全局 `s.intel.mu.Lock()` 全程包裹数据库查询与最高 256 MiB 数据解压解析，高并发下引发严重锁排队。
- **最小修复**：为空结果维护带 `checked` 时间戳的负缓存状态（遵守 `ipIntelRecheck` 间隔），并用 `singleflight` 将 DB 读取与解压解析移出全局互斥锁，仅在原子切换内存指针时短持锁。
- **单测设计**：空表下并发调用 100 次 `IPIntelTable`，断言周期内仅查询 DB 1 次；加载慢速数据集期间并发读取已有表不被阻塞。

---

## 三、P1 级缺陷：账务、支付、订单与幂等事务（10 项）

| 编号 | 位置（`panel/internal/module/`） | 根因摘要 | 最小修复建议 |
|---|---|---|---|
| **PMON-01** | `ledger/handler/handler.go:95-109`、`ledger/service/posting.go:131-136` | 人工调账事务提交后才做 `money.ToCents` `int64` 范围检查；越界时 DB 已提交而 HTTP 报错并释放幂等键，重试可重复入账 | 在账本事务内 `SetBalances` 前执行 `money.ToCents` 范围校验 |
| **PMON-02** | `ledger/service/adjust.go:94-101`、`commission/service/{transfer,withdraw}.go`、`idempotency/handler/middleware.go:141-156` | 人工调账、手动佣金转余额、提现申请在事务外由中间件完成幂等，提交与落库之间存在双花/重复执行故障窗口 | 复用 `CompleteBound` / `withReply` 模式，在资金事务内原子完成幂等落库与绑定 |
| **PMON-03** | `idempotency/repo/repo.go:54-62,103-113`、`idempotency/task/task.go:59-63` | 幂等清理仅按首次 `created_at` 删除，未排除 `in_flight` 也不看 `completed_at`，可误删刚接管或刚完成的老键 | 仅清理终态且 `completed_at < before` 记录，使用 `FOR UPDATE SKIP LOCKED` 并保留 generation 校验 |
| **PMON-04** | `payment/provider/epay/epay.go:186-195`、`payment/service/late_refund.go:159-167` | 易支付用 `trade_no:trade_status` 合成退款事件号，同一笔收款先部分退款再全额退款时事件号撞车，全额退款被吞为 `AlreadyHandled` | 使用渠道稳定退款单号或按退款金额语义生成可区分事件键，并保留原始退款事实 |
| **PMON-05** | `payment/service/late_refund.go:129-167`、`payment/service/record.go:188-205` | 退款自动冲销仅按 `ProviderID + PaymentRef` 查原收款，未复核通知 `OutTradeNo` 与原 `PaymentIntent` 一致性 | 自动冲销前加载原 `PaymentIntent`，核对商户单号、渠道与订单关联，冲突时转挂账告警 |
| **PMON-06** | `payment/service/{intent,record}.go`、`payment/repo/intents.go:159-169` | 两阶段占位意图提交时 `ProviderRef=nil`，BTCPay/Coinbase 等带建单发票号的渠道在补写前收到回调会跳过发票绑定检查，且补写缺反向核对 | 区分是否具建单发票号的渠道，未完成绑定前拒绝/延迟结算或原子条件绑定，补写前核对已有收款（保留 EPay/CoinPayments 既有规则） |
| **PMON-07** | `order/service/change_basis.go:152-171`、`order/service/proration.go:201-204` | `basisOf` 将零实付全额赠送订单的金额贡献归零，但仍累加其付费周期/流量分母，换套餐抵扣或退款时可把赠送时长折算出真实余额 | 仅对 `paidPart > 0` 的订单累计付费时长与流量基数，赠送部分独立归入赠送时长口径 |
| **PMON-08** | `order/service/late_repurchase.go:60-85,162-181` | 迟到款自动重买在获取订阅行锁前检查 `OrderedSince`，并发续费提交后仍可能多买一期 | 续费路径在取得订阅锁后重新执行 `OrderedSince`，新购路径在串行化保护内复核 |
| **PMON-09** | `order/service/settle.go:40-45`、`payment/service/record.go:450-460` | 已注销账号此前由用户取消或超时的订单因 `CancelReason != ReasonAccountDeleted`，迟到款被自动转入已注销账号余额 | 判断是否自动转余额前统一核对用户当前注销状态，已注销账号一律保留挂账 |
| **PMON-10** | `reseller/service/center.go:23-38,113-150,181-225` | `requireActive` 在事务外以 `lock=false` 读取分销资格、专属折扣与每日限额，后台并发暂停或改价无法约束在途资金操作 | 在 `withReply` 资金事务内带行锁重读分销商记录与统一配置后再计价扣款 |

---

## 四、P1 级缺陷：认证、授权与外链安全（6 项）

| 编号 | 位置（`panel/internal/`） | 根因摘要 | 最小修复建议 |
|---|---|---|---|
| **PAUTH-01** | `module/identity/service/legacy_password.go:91`、`repo/passwords.go:82` | 旧 bcrypt 口令登录成功自动迁 Argon2id 使用覆盖式 `UpsertPassword`，并发密码重置提交的新口令可能被旧迁移覆写 | 改为事务内锁用户及旧凭据、核对旧哈希仍匹配且新表无记录后 `ON CONFLICT DO NOTHING` |
| **PAUTH-02** | `module/identity/service/two_factor.go:312` | `AdminResetTwoFactor` 缺少禁止管理员代重置本人的限制（与 `admin.go:209` 改密规则不一致），绕过本人关 2FA 的口令+验证码校验 | HTTP 后台入口拒绝 `userID == principal.UserID`，本机恢复命令收归私有方法 |
| **PAUTH-03** | `module/auth/service/mail_link.go:109,133,143` | 邮件登录链接先查邮箱再读凭据纪元，与后台改邮箱并发时旧邮箱链接可绑定新纪元且消费端漏复核当前邮箱归属 | 签发前按 UID 复核规范化邮箱，将邮箱 HMAC 与 UID/纪元共同绑定，消费时复核当前邮箱 |
| **PAUTH-04** | `module/auth/service/store.go:417`、`auth/service/login.go:300` | 快捷登录 Lua 消费脚本校验了源会话纪元却未返回给 Go 层，Go 层重读最新纪元建会话，并发改密/踢设备/开 2FA 窗口可能放行 | Lua 脚本返回已验纪元并由 `createScript` 原子比对，同时复核源会话未被单独吊销 |
| **PAUTH-05** | `module/auth/service/admins.go:38`、`auth/service/session.go:112` | DB 提交后补充吊销 Redis 失败仅打日志无重试；用户端 refresh 缺账号状态与管理员身份复核 | 将提交后吊销任务随事务持久化重试，并在用户端 refresh 补齐账号状态复核 |
| **PAUTH-06** | `module/webhook/service/guard.go:46` | Webhook 自维护 `checkIP` 漏掉 `ip.WithZone("")`，与公共 `safehttp.IsPublicAddr` 行为不一致 | 删除重复地址判定，统一复用 `safehttp.IsPublicAddr` 与 `safehttp.CheckDialAddr` |

---

## 五、P1 级缺陷：订阅、节点与公共基础设施（9 项）

| 编号 | 位置 | 根因摘要 | 最小修复建议 |
|---|---|---|---|
| **PSUB-01** | `panel/internal/module/subscription/render/sip008.go:29-37` | `nodeToSIP008` 遗漏 `n.takeCredential(proxyUUID)`（其余 9 个渲染器均已调用），入口链式 SS 节点凭据未派生且暴露原始用户 UUID | 补齐 `n.takeCredential(proxyUUID)` 并加 SIP008 链式凭据单测 |
| **PSUB-02** | `panel/internal/module/subscription/render/fake.go:113-121` | 假订阅 `fakeWalker.text` 仅替换纯 IP 与精确等于 `w.realHost` 的域名，漏替换 `IP:port` 及非 `n.Host` 的独立入口/下行域名 | 扩展替换规则覆盖 `IP:port`、括号 IPv6 及节点关联的全部真实入口/下行主机名 |
| **PSUB-03** | `panel/internal/module/subscription/service/pull.go:167-219` | `Pull` 在 `allowFetch` 限流前先完成 `deliverableNodes`、全量渲染、`InfoNodes=true` 二次全量渲染与两次水印，超限凭据可放大 CPU/内存开销 | 将 `allowFetch` 前置到渲染之前，并复用首次渲染结果计算 ETag（同步解决 `PPERF-09`） |
| **PSUB-04** | `panel/internal/module/node/channel/poll.go:230,272,325` | HTTPS 长轮询会话表无每机/全局数量上限；`deliverEnd` 阻塞 `<-p.done` 不响应 `r.Context().Done()`；`pollSend` 队满取消未写 503 | 增加每机/全局会话上限、`select` 监听 `r.Context().Done()` 并显式写 503 |
| **PSUB-05** | `panel/internal/module/node/channel/ws.go:100-114` | 未认证 `wsEnroll` 先升级 WebSocket 再执行 10s 内层 TLS 握手且缺并发握手上限 | 在 Upgrade 前/握手层加有界信号量与按源 IP 并发限制 |
| **PPKG-01** | `panel/db/migrations/ledger.go:196-204` | `migrate(p)` 取消/超时（含 `*goose.PartialError`）后仍用已取消 `ctx` 调用 `recordRun`，致已执行迁移漏记账 | 使用 `context.WithoutCancel(ctx)` + 独立短超时记录迁移账本 |
| **PPKG-02** | `panel/internal/pkg/crowdsec/crowdsec.go:228-262` | 6h 增量窗口不淘汰过期条目，满 `MaxStoredGrey`（100,000）后持续丢新规则；`key(d)` 未规范化 IP/CIDR 致撤销漏删 | 写入前淘汰过期项并统一用 `netip.ParseAddr`/`ParsePrefix` 规范化键 |
| **PPKG-03** | `panel/internal/pkg/geoip/geoip.go:219-275` | `Lookup` 遗漏 `addr.Unmap()`（`::ffff:x.y.z.w` 绕过私网短路且分裂缓存）；`Close()` 未持 `reloadMu` 与 `maybeReload()` 竞态 | 入口统一 `addr.WithZone("").Unmap()`；`Close()` 加 `reloadMu` 保护 |
| **PPKG-04** | `panel/internal/pkg/dbbackup/manifest.go:349-364` | `openAndLockCheckpoint` 用 `os.OpenFile(O_CREATE\|O_RDWR)` 未带 `O_NOFOLLOW`/`O_NONBLOCK` | 与同包 `openPathReadOnly` 对齐，补齐 `O_NOFOLLOW` 防符号链接穿越 |

---

## 六、P1 级缺陷：前端安全与业务竞态（7 项）

| 编号 | 位置（`panel/frontend/src/`） | 根因摘要 | 最小修复建议 |
|---|---|---|---|
| **PFE-02** | `customer/screens/common/PayFlow.tsx:60,456,541-572` | 支付跳转 `redirect_url` 缺客户端 `http(s):` 协议校验 | 跳转前强制 `new URL` 校验 `protocol === 'https:' \|\| 'http:'` |
| **PFE-03** | `customer/screens/checkout/model.ts:166`、`Confirm.tsx`、`NodeConfirm.tsx` | 模块级单例 `placedOrders` 登出/切号未清空，SPA 切号可召回上一账号待付单号 | 注册至登出/切号清理钩子，随 `sub` 变更清空 |
| **PFE-04** | `admin/screens/marketing/Commission.tsx:222-231` | 批量记录打款幂等键仅按 `w.id` 缓存未含 `body`，修改流水号重试触发 `409 idempotency_key_reuse` | 幂等键缓存键纳入 `body` 哈希或在字段修改时重置键 |
| **PFE-05** | `Confirm.tsx`、`NodeConfirm.tsx`、`Topup.tsx`、`ManualOrder.tsx`、`OrderActions.tsx` | 缺少同步 `useRef` 重入锁，同帧双击可并发触发建单/查单；`Topup.tsx:69` 漏将 `reopening` 纳入 `dismissible` | 增加同步 `inFlightRef` 守卫并修正 `dismissible` 条件 |
| **PFE-06** | `admin/screens/reseller/Resellers.tsx:94` | 分销商 `telegram_url` 直接渲染 `<a href>` 缺客户端协议校验 | 客户端渲染前校验 `https:`/`http:` 协议白名单 |
| **PFE-07** | `admin/screens/content/*`、`dash/api.ts:375`、`marketing/Commission.tsx`、`users/UserActions.tsx` 等 40+ 处 | 动态 URL 路径参数未做 `encodeURIComponent` | 统一封装路径段编码工具并覆盖全部动态拼接点 |
| **PFE-08** | `ui/ConfirmModal.tsx:30-56` | 后台长按确认模式未向 `HoldButton` 透传 `busy` 且缺同步重入锁 | 透传 `busy` 并增加同步重入锁 |

---

## 七、P1 级缺陷：工单、报表与全仓 SQL/缓存性能（11 项）

| 编号 | 位置 | 根因摘要 | 最小修复建议 |
|---|---|---|---|
| **POPS-01** | `content/repo/pages.go:173-205`、`content/service/customer.go:93-118` | 无在用套餐用户搜索时 `recheck` 拉回最多 200 篇全文（单篇最高 10 万字）进 Go 内存，且 `LIMIT 200` 早于去重漏命中 | SQL 侧先按 `matched=true` 与 `slug` 去重过滤，再分页投影摘要字段 |
| **POPS-02** | `report/service/traffic.go:34-39,124-129,296-315` | `NodeTraffic`/`UserTraffic` 在参数校验归一化前用原始纳秒级 `SnapshotAt`/`Range`/`Limit` 拼 Redis 缓存键，可绕过 30s 缓存并膨胀键空间 | 先完成窗口/范围校验与秒级/分钟级对齐归一化，再构造缓存键 |
| **PPERF-02** | `panel/db/migrations/`（`node_user_traffic_hourly`） | 缺 `(subscription_id, hour_start)` 索引，账号注销清理触发 400 天全表扫描 | 补充复合索引 `CREATE INDEX CONCURRENTLY ... (subscription_id, hour_start)` |
| **PPERF-03** | `panel/db/migrations/`（`subscription_fetch_log`） | 缺 `(ip_hash, fetched_at DESC)` 索引，`autoBan` 与 IP 画像反复全扫 7 天窗口 | 补充复合索引 `(ip_hash, fetched_at DESC)` |
| **PPERF-04** | `fleet/handler/pdnd_gzip.go` | `gzipCache` 只增不减无上限/淘汰策略 | 改为有界 LRU 或随版本变更驱逐 |
| **PPERF-05** | `security/`（`IPProfileOf`） | 循环逐条调用 `VerdictOf` 形成 N+1 查询 | 改为批量查询接口一次聚合 |
| **PPERF-06** | `security/` 行为规则定时任务 | 每 10 分钟拉取 30 万行并解密 60 万次 | 改为增量游标/时间窗口扫描并缓存已计算结果 |
| **PPERF-07** | `security/`（`ReplaceSubRuleHits`） | 每次全量 `DELETE + INSERT` 引发 PG 表膨胀与锁竞争 | 改为差异化 `UPSERT` + 精确删除失效条目 |
| **PPERF-08** | `panel/db/migrations/`（`guard_gateway_history`） | 缺 `ip` 索引 | 补充 `ip`（或 `(ip, at DESC)`）索引 |
| **PPERF-09** | `subscription/service/pull.go` | 开启 `InfoNodes` 时完整渲染并加水印两次（与 `PSUB-03` 同源） | 与 `PSUB-03` 合并修复，单次渲染复用结果 |
| **PPERF-10** | `panel/db/migrations/` 与工单/列表搜索 | 全库无 `pg_trgm` / GIN 索引，多处前导通配 `ILIKE '%...%'`（含工单正文）触发全表扫描 | 高频检索列加 `pg_trgm` GIN 索引或限定前缀匹配/分页上限 |

---

## 八、P2 级缺陷分类索引（共 52 项）

- **账务与支付（10 项）**：渠道交易身份/人工开单与标付长度校验统一、巡检与读快照边界、付款门槛、优惠券批量生成参数边界等。
- **认证与安全（14 项）**：跨服务商凭据隔离、限流计数窗口独立、人机验证配置变更态一致性、审计日志脱敏与规则包标识一致性、并发停用生效延迟与事务锁序统一。
- **订阅与节点（9 项）**：`surfboard.go`/`loon.go` 逗号分隔符校验、`usage/service/tally.go` 跨成员超限条目计入节点总量、`clash_meta.go` `O(N×E)` 过滤、`doh_resolve.go` 满表清空与请求 ctx 绑定、`OnlineIPs` 缺条目上限、`watermark.go` 正则未锚定。
- **工单/内容/实时/通知（10 项）**：`realtime` 缓冲满丢事件与 `byOwner` 共享配额、`SendBulkMail` 主题防 `\r\n`、SMTP/证书探测内网 IP 防护、`appearance` 插槽解析限长与 `url(` 拦截、`domainRoles.build` 错误扩域与 `sanitizeIcon` 允许 `data:image/svg+xml`。
- **基础设施（7 项）**：`X-Real-IP` `Unmap()` 规范化、`geosite.addSite` 校验时机、`jobs.PurgeInBatches` 参数校验、`SealLocalBackup` 失败清 `.seal`、`tglink` 绑定节流、`db.Savepoint` 标识符校验。
- **前端与性能（12 项）**：`theme-boot.js` CSS 变量拦截 `url(`、Shadowrocket `btoa` 非 Latin1 兼容、CSV 导出漏 `\t`/`\r`、`coverCache`/`ruleSetCache` 缓存边界、`guard_events` 缺 `(verdict, at DESC)` 索引、`report/cache.go` 缺 `singleflight`。

---

## 九、建议修复批次顺序

1. **第一批（阻断级 P0 + 资金口径最高风险）**：`PFE-01`、`PPERF-01`、`PMON-01`、`PMON-02`、`PMON-03`、`PMON-07`；
2. **第二批（支付退款/分销 + 认证吊销）**：`PMON-04..06`、`PMON-08..10`、`PAUTH-01..06`；
3. **第三批（订阅防泄露 + 高频索引性能）**：`PSUB-01..05`、`POPS-01..02`、`PPERF-02..10`、`PPKG-01..04`；
4. **第四批（前端竞态与编码 + P2 批量清理）**：`PFE-02..08` 及各模块 P2。
