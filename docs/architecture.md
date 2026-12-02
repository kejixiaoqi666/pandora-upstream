# 面板后端架构（换栈设计，P0）

状态：已定稿（2026-10-12）。工程取舍按根 CLAUDE.md 的原则定；第 18 节的产品问题由用户定：Q3 佣金按订单总额（含余额抵扣），其余按建议。
实现：P1–P6 已按本文落地，P7 删除了旧栈（2026-10-13）。下文保留当时的决定与理由；实现与设计不同的地方已改成实现，并就地注明。
依据：2026-10-12 的六份只读调查（`.claude/p0/` 下的 api、auth、db-money、db-rest、jobs-infra、node，不入库）。
下文的「现状」只写到能说明取舍的程度；细节和出处以调查报告为准。

---

## 1. 一页决定

| # | 决定 | 理由 |
|---|---|---|
| 1 | 只有一个二进制 `pandora`，子命令为 `serve`、`worker`、`migrate`、`admin`、`backup` | 根 CLAUDE.md 要求一个进程带子命令。重活放 worker，serve 只管请求。原设计的 `pay` 没有做：支付渠道只在后台管理 |
| 2 | serve 开三个监听：public HTTP、admin HTTP、节点 gRPC（mTLS 由面板进程自己终结） | public 和 admin 都把 SPA 挂在 `/`，也都有 `/v1/auth/*`，合不进一棵路由树；分两个监听，nginx 几乎不用改 |
| 3 | 每个模块拆成 `model / repo / service / handler / task` 五个子包，用 depguard 钉住分层 | Go 只能按包限制 import。拆到子包，「handler 不碰数据库」才能交给 lint 检查 |
| 4 | 去掉多租户和 RLS；迁移重写为新基线，每个模块一个文件，都有 Down | 产品不做多租户；还没有生产部署 |
| 5 | 库内只保留约束类的东西（CHECK、UNIQUE、FK、追加写触发器、账本配平、认证材料守卫），业务状态机和编排搬进 Go | 规矩 1、4、5：业务规则放 service，数据约束放库 |
| 6 | 钱：库里用 `NUMERIC(20,2)`，单位是元，Go 里用 `decimal.Decimal`；/v1 的 JSON 仍是整数分；所有按比例的计算向零截断，只截一次 | 前端不改；逐分与现状一致 |
| 7 | 鉴权：15 分钟 JWT（HS256 钉死，按域分密钥，带 kid）；会话存 Redis；refresh 放 HttpOnly cookie，带轮换和重放检测；Redis 不可用时回 503 | 栈表要求；吊销保持「下一个请求就生效」 |
| 8 | 后台权限只分有和没有：在管理员名单里且账号 active 就能做全部后台操作；没有角色、权限码、临时提权，后台路由只要求已登录 | 用户 2026-10-12 定（Q8）；非管理员登不进后台，取消管理员时当场吊销其后台会话，不需要每请求查库 |
| 9 | 节点通道：一台服务器一个身份、一条 `Session` 双向流，节点通过消息里的 node_id 区分；`Enroll` 用一次性令牌换客户端证书 | 用户先前定过「无逐节点安装命令、服务器卡片显示会话状态」；一台机器 60 个节点不用 60 份身份 |
| 10 | 删掉 UniProxy、Ed25519 签名通道、配置签名、节点 SSE、nonce；离线发布密钥（签二进制）的位置保留，不在本阶段实现（10-20 已做成节点在线升级，见 11.6） | mTLS 直达面板进程后，签名和 nonce 防的东西已由 TLS 承担 |
| 11 | 定时和异步工作全部进 asynq，Scheduler 只在 worker 里跑一份；库里的 `SKIP LOCKED`、租约和状态条件原样保留，作为第二道保险 | 库仍是事实来源；任务丢了有对账任务补 |
| 12 | 删掉审计哈希链，审计表保持追加写：触发器加上收回运行角色的 UPDATE/DELETE 权限 | 哈希链没有生产读取方，又是全局串行点和大部分 40001 的来源 |
| 13 | 实时事件由 service 在事务**提交后**发到 Redis，删掉 `notify_change` 触发器和库到 Valkey 的桥 | 「回归普通」；事件源收拢到各表的属主 service |
| 14 | 幂等键留在 PG，与业务写在同一个事务；认领 SQL 从中间件挪进 idempotency 模块的 repo | Redis 做不到和业务同事务；中间件不碰库 |
| 15 | 配置用 viper：`/etc/pandora/config.yaml` 加 `PANDORA_` 前缀的环境变量；秘密走环境变量或 `*_FILE` | 栈表要求；秘密不进配置文件 |
| 16 | 主密钥只做根密钥，按用途用 HKDF 派生子密钥；密文头带 key id | 现在一把密钥同时用作 AES 密钥和 HMAC 盐，是公认的坏做法 |
| 17 | 新旧并存到 P7：新代码在新目录，旧代码保持能编译、只修阻断问题，P7 一次删掉（已在 P7 删除） | 旧包互相 import，按模块逐个删会让旧二进制编译不过；没有部署，并存期只占仓库 |

---

## 2. 进程与运行形态

### 2.1 子命令

| 子命令 | 内容 |
|---|---|
| `serve` | public HTTP（缺省 127.0.0.1:9000）、admin HTTP（127.0.0.1:9001）、节点 gRPC（公网端口，缺省 `:9443`）；SSE hub；节点会话管理；心跳合并；pprof 只监听回环 |
| `worker` | asynq Server 和 Scheduler，跑第 12 节的全部任务 |
| `migrate up / down / status` | goose；使用迁移专用 DSN（表属主角色）；`down` 回退一个版本 |
| `admin …` | 原 adminctl：create、reset-password、grant、revoke、list、has-admin；口令只从 stdin 读 |
| `backup …` | 原 backup-webdav：dir、seal-local、verify-local-seal、webdav-upload、init-signing-key、verify-manifest，供备份脚本调用；使用自己的最小配置加载器，不读完整的 viper 配置、不连库 |

命令行框架用 cobra（与 viper 同一作者，社区最常见的组合）。

### 2.2 合成一个 serve 后丢掉的隔离，怎么补

| 原来靠进程隔离得到的 | 现在怎么补 |
|---|---|
| public 被打爆时不拖垮 admin 和节点 | nginx 分区限流（已有）；每个监听各自的 `http.Server` 超时和最大并发（信号量中间件）；serve 设置 GOMEMLIMIT；重活全放 worker |
| Argon2 槽位分开 | 两个信号量：public 一个、admin 一个 |
| 连接池预算分开 | 一个池，上限按原来三者之和或更低；worker 另有一个池 |
| 节点网关不依赖 Redis | 节点会话的鉴权、名单下发、流量入账都不依赖 Redis；只有「变更通知」走 Redis，Redis 断了退回定时比对纪元（第 13 节） |

### 2.3 单实例

serve 按单实例设计：SSE hub、节点会话表、心跳合并都在进程内存里。多实例不在本阶段的范围；需要时，节点会话改为按服务器做一致性哈希，SSE 本来就经 Redis 广播。

---

## 3. 目录与分层

### 3.1 目录

```
panel/
  cmd/pandora/main.go            cobra 根命令，只做装配
  internal/
    app/                         各子命令的装配（serve.go、worker.go …），模块注册
    pkg/                         与业务无关的基础设施
      config/  log/  db/  tx/  redisx/  errs/  httpx/  reqid/  reqmeta/
      jwtx/  authn/  crypto/  ratelimit/  pagination/  money/  jobs/
      realtime/  route/  geoip/  dbbackup/  testkit/
    module/
      <模块>/
        model/                   GORM 结构体：只有字段和标签
        repo/                    唯一 import gorm 的地方
        service/                 业务规则、状态机、事务边界；对外提供的接口
        handler/                 gin 处理器、每个接口的请求与响应 DTO、路由注册
        task/                    asynq 任务处理器（只调本模块 service）
        render/                  （仅 subscription）订阅格式渲染：纯函数，不依赖任何模块、不碰数据库；node 模块用它的 Node 类型交线路
        protocol/                （仅 node）协议 schema、校验、抹敏感值、端口 L4、内核字段翻译：纯函数，规则同 render
        grpc/                    （仅 node）节点通道的 gRPC 服务（接入与会话），地位同 handler：只调本模块 service
        provider/                （仅 payment）渠道适配（易支付、BTCPay Server、CoinPayments；外部 HTTP 走 `internal/pkg/safehttp`）
  db/migrations/                 新基线（goose，embed 进二进制）
  tools/depguardgen/             从 internal/module/ 生成 .golangci.yml 的 depguard 规则
proto/                           节点协议源文件（buf）
nodeapi/                         buf 生成的 Go 代码，单独的 Go module，panel 和 pdnd 用 replace 引用
```

旧代码（`internal/api`、`internal/domain`、`internal/middleware`、`internal/platform`、`migrations/`、`cmd/aegis-*`）原地保留到 P7，已在 P7 整体删除。`module/realtime` 只有 handler（`GET /v1/events`），不拥有表。

### 3.2 分层规则（depguard 钉住）

| 规则 | depguard 写法 |
|---|---|
| handler 不碰数据库 | `**/module/*/handler/**` 禁止 `gorm.io/gorm`、`internal/module/*/repo`、`internal/pkg/db` |
| task、grpc 不碰数据库 | `**/module/*/task/**`、`**/module/*/grpc/**` 同上 |
| service 不直接用 GORM | `**/module/*/service/**` 禁止 `gorm.io/gorm`；事务通过 `pkg/tx` 的接口 |
| 只 import 本模块的 repo | 每个模块一条规则：`module/<m>/**` 禁止 `module/<其他>/repo`、`module/<其他>/model` |
| 跨模块只调 service | 同上；允许 `module/<其他>/service` |
| 中间件不碰数据库 | `internal/pkg/httpx/**`、`internal/pkg/ratelimit/**` 禁止 `gorm.io/gorm`、`internal/pkg/db` |
| model 只放字段 | `**/module/*/model/**` 禁止 `internal/module` |
| 基础设施不依赖业务 | `internal/pkg/**` 禁止 `internal/module`、`internal/app` |
| 不回到旧栈 | 新目录禁止 `go-chi/chi`、`pgx/v5/pgxpool` |
| 纯函数包 | `**/module/*/render/**`、`**/module/*/protocol/**` 禁止 `internal/module`、`gorm.io`、`internal/pkg/db`、`internal/pkg/tx` |
| 模块之间不循环 | Go 编译器本身会拒绝包循环；另外在 service 之间约定依赖方向（第 4.2 节） |

每个模块的规则由 `panel/tools/depguardgen` 从 `internal/module/` 目录生成到 `panel/.golangci.yml`（不手改），CI 用 `go run ./tools/depguardgen -check` 检查生成结果没有漂移。不再写自研的源码扫描测试。

### 3.3 事务

- `pkg/tx.Manager.Do(ctx, func(ctx) error)` 开事务，把 `*gorm.DB` 放进 ctx；repo 一律通过 `db.From(ctx)` 取连接。这样同一个 ctx 里跨模块调 service 也在同一个事务里。
- 事务边界只在 service 的公开方法上。被别的 service 调用的方法不再自己开事务，而是加入调用方的事务（`Do` 发现 ctx 里已有事务就直接复用）。
- 提交后的动作用 `tx.AfterCommit(ctx, fn)` 登记，包括发事件、入队任务、Kick 投递；回滚时丢弃。
- 隔离级别缺省 READ COMMITTED，加显式行锁（`FOR UPDATE`、`SKIP LOCKED`）。不再缺省走 SERIALIZABLE 和带闸重试。

### 3.4 GORM 用法

- 不用 AutoMigrate；不用 `Save`（它写全部列）。更新一律用 `Model(...).Select(列...).Updates(...)` 或 `UpdateColumn`。
- 每次调用都带 `WithContext`（`db.From(ctx)` 已经带上）。
- 打开 `TranslateError: true`，唯一约束冲突在 repo 里映射成领域错误。
- 复杂的读用 `Raw` 加命名参数，SQL 只写在 repo 里。
- 关联只在需要时 `Preload`，列表页禁止逐行查（N+1）；需要的时候由属主模块提供批量读接口。
- `updated_at` 交给 GORM 的 `autoUpdateTime`，库里不再保留 `set_updated_at` 触发器。

---

## 4. 模块与表属主

### 4.1 属主表

每张表只有一个属主模块。别的模块要数据，调属主模块的 service。

| 模块 | 拥有的表 | 说明 |
|---|---|---|
| identity | users、user_passwords、user_groups、registration_sessions、verification_codes、invite_codes、referrals、referral_changes（视图 effective_referrals）、user_generation_jobs | 注册、口令、用户资料、批量建用户、注销。user_groups 从 adminops 收回来；referrals 在注册时写入、只追加，后台改邀请人追加到 referral_changes，「当前邀请人」一律读 effective_referrals（每人取最新一条改动，没有改动取注册时的），佣金模块调 identity 读 |
| auth | admins（管理员名单）；Redis 里的会话、refresh、快捷登录 | 登录、刷新、登出、重认证、管理员授予与取消、最后一个管理员保护。原 sessions、refresh_tokens、quick_login_tokens 三张表不再建 |
| settings | settings（键值加类型化访问器）、feature_switches | 原 system_settings 和 tenants.settings 合到这里。各模块通过 settings service 的类型化方法读写自己那组键（如 `settings.Commission()`） |
| catalog | plans（含类型 kind、流量重置价与次数上限）、plan_visible_groups、plan_versions、prices（含一次性的有效天数）、entitlements、quota_definitions、plan_node_pools（按套餐绑定线路，改动立即生效）、node_products、node_product_prices（独立节点商品，00108，2026-11-12 从 node 迁来） | 套餐只分订阅（按时间）与一次性（按流量）两类（00056）；没有库存、限购、流量包 |
| order | orders、order_items、order_reservations、order_reservation_events | 下单、报价、结算编排、预留与释放（预留只管券占用与余额冻结）；订单种类含一次性叠加 stack（00052） |
| payment | payment_providers、payment_intents、payments、payment_events、late_payment_cases | 渠道适配、回调、查单、挂账。adminops 那套渠道写法删掉 |
| ledger | ledger_accounts、ledger_transactions、ledger_entries、balance_holds | 记账、余额、冻结、调账 |
| promo | coupons、coupon_plans、coupon_redemptions | 优惠券（会员折扣与券的限定周期已在 00054 删除） |
| commission | commission_entries、withdrawals、commission_transfers、commission_user_overrides、commission_forfeitures | 佣金计提（订单结算时经 order 的 PaidHook；可开三级分销，每级一条条目）、解冻、提现审核与打款、转余额（提现关闭时解冻后自动转）、按用户单独的比例与计佣范围。commission_transfers 记每笔佣金转余额，与账本的 commission_to_balance 交易一一对应，自动转的带 entry_id；账号注销时（identity 经端口在同一事务里调）作废名下冻结、待复核的条目，驳回在途提现，剩下的可提现佣金作废并记进 commission_forfeitures；可用佣金按本模块的表算（已解冻 − 未驳回的提现 − 已转余额 − 注销作废） |
| giftcard | gift_card_templates、gift_card_prizes、gift_card_codes、gift_card_redemptions、gift_card_batches | 发放调 subscription、ledger 的 service |
| subscription | subscriptions、subscription_events、subscription_credentials、quota_balances（含本期赠送 bonus_value，00053）、node_grants（独立节点授权，00107，2026-11-12 从 node 迁来）、traffic_reset_logs、subscription_usage_daily、subscription_fetch_log、subscription_trials、subscription_domain_groups、subscription_domains、subscription_domain_group_user_groups（订阅域名分组，00048） | 状态口径（生效、可救回、已停用）只在这里定义；节点上报的扣量调它的批量扣量方法 |
| node | servers、nodes、node_pools、node_pool_user_groups、server_identities、bootstrap_tokens、node_outbounds、node_routes、route_groups、route_group_members、node_metrics、node_relays（中转节点，00045）、node_ech_keys（ECH 密钥，00045） | 后台编排、gRPC 会话、接入（签证书用 fleet 的 CA）、流量与在线入账的编排（事务、重试、节点倍率与节点本周期用量；留档、扣量、汇总在 usage）。设计里的 node_configs、node_config_applications、node_user_traffic_daily、node_tasks 没有建：配置文档每次由节点与路由表现算，应用结果按会话回执记在 nodes 上，小时汇总在入账时同事务写 |
| usage | node_traffic_reports、node_traffic_hourly、node_user_traffic_hourly、node_alive_ips、node_usage_daily（2026-11-12 从 node 拆出，表不改名） | 节点上报的流量留档、经 subscription 扣量、小时汇总；在线来源与每日历史；这些数据的读（节点列表在线与流量、设备计数、订阅流量历史、报表聚合、防御画像用量）与保留、压缩（定时任务仍是 node 的 retention:node、node:compact，按表委托） |
| fleet | node_ca（面板 CA）、server_upgrades（在线升级任务，00060）（2026-11-12 从 node 拆出，表不改名） | 节点 CA 的生成、封存与签发；在线升级的判定、建任务、下发、回报与对账、超时巡检、后台升级视图；节点端发布包下载、校验和与安装脚本（不碰表）。服务器事实、会话与下载地址经 fleet 的 Servers 端口由 node 实现 |
| notify | announcements、notification_templates、notification_preferences、notification_deliveries、notification_inbox、notification_events、notify_scan_cursors、telegram_bindings、telegram_bind_codes、telegram_ticket_messages、admin_alerts | 站内信、邮件、Telegram（含管理员群组提醒与工单提醒消息映射）、后台告警中心 |
| support | tickets、ticket_messages、ticket_macros、ticket_attachments、ticket_attachment_blobs | 工单（含图片附件） |
| content | content_pages | 内容页 |
| appearance | site_themes、site_slots | 主题和槽位 |
| webhook（原 plugin） | plugin_hooks、plugin_hook_deliveries | 插件钩子 |
| audit | audit_events、ip_cluster_reviews | 审计写入与查询、风控聚类复核 |
| security | guard_events、guard_login_sources、guard_probe_daily、guard_pull_daily、guard_rule_hits、guard_rules、guard_verdicts（2026-11-12 由 guard 模块改名，表名不改）；node_defense_settings、node_defense_group_settings、node_defense_policies、node_defense_rules、node_defense_exemptions、node_defense_own_sources、node_defense_bundle、node_defense_signing_key、node_defense_status、node_defense_hourly、node_defense_daily、node_defense_watermarks、node_defense_auth_sources、node_defense_observation（节点防御，2026-11-12 批 4.5b 从 node 迁入，表名不改） | 安全板块：订阅拉取与网站入口的守卫（名单、模式、风险评分与蜜罐、拦截事件）、登录来源、扫描探测统计、行为判定与案件、画像与溯源、告警；节点防御（入账、开关与分组覆盖、规则与豁免、策略、规则包编译签发、决策、画像、告警、灰名单与 CrowdSec）。往节点推开关与规则包在 node 的会话层 |
| idempotency | idempotency_keys | Claim、Complete、Replay |
| report | activity_daily、revenue_report_adjustments、integrity_checks | 看板、营收报表与数据巡检结果；其余数据一律调属主 service 的聚合读接口（巡检的检查也是属主 service 的只读方法） |

原来的 adminops 不再作为一个模块：用户管理归 identity 和 auth，目录归 catalog，渠道归 payment，看板归 report。

### 4.2 依赖方向

```
report ─┐
giftcard ─► order ─► catalog
           │  ├────► payment ─► ledger
           │  ├────► promo
           │  └────► subscription ─► catalog
commission ─► order（PaidHook 与 PaidOrder 类型）, ledger, identity, settings, audit
             （order 只经 PaidHook 接口回调 commission，不 import 它，不成环）
node ─► fleet, usage, subscription, catalog, settings, access（会话收到访问留证上报后调 access 入账）, security（节点防御：入账、开关、规则包、认证来源、保留期）
security ─► usage（扫描来源类型）；security 不 import node，服务器 / 节点 / 权限组事实与 IP 情报经它定义的 DefenseNodes 端口由 node 实现
usage ─► subscription（扣量与 uid 换订阅；usage 不 import node，上报类型与名单判定自己定义）
fleet ─► audit（升级审计；fleet 不 import node，服务器事实、会话与下载地址经它定义的 Servers 端口由 node 实现）
report ─► usage（订阅流量排行、流量质量）
identity ─► access（后台账号的节点访问读）
notify, support, content, appearance, webhook ─► identity, settings
identity, auth ─► settings, audit
所有模块 ─► audit, idempotency, settings（三者不依赖任何业务模块）
```

需要反向通知的地方（例如订单结算后 subscription 要开通、node 要知道名单变了）用两种普通做法：上游 service 调下游 service（结算编排在 order 里，order 调 subscription 开通），或者下游在 service 构造时注册回调。不引入事件总线。

### 4.3 跨模块读的处理

后台看板和详情页现在直接读十几张表。换栈后由属主模块提供批量读方法（例如 `order.Service.SummaryByUsers(ids)`、`ledger.Service.Balances(ids)`），report 和 handler 拼装。每个方法一条 SQL，不逐行查。

---

## 5. 数据库

### 5.1 去多租户

| 项 | 做法 |
|---|---|
| tenant_id 列、复合外键、`UNIQUE(tenant_id, id)` | 全部去掉，外键改为单列；唯一约束去掉 tenant 前缀（例如 `UNIQUE(email)`） |
| tenants 表 | 删除。时区、站点名进 settings（10-16 起全系统只有人民币，不再有币种设置）；`settings jsonb` 拆成普通键。站点名只认 settings 的 `site.name`（10-14 起主题 branding 不再有站点名，入口页 `<title>` 由服务端按它写） |
| RLS、`current_tenant_id`、`set_config`、`db.Scope` | 全部删除 |
| 每租户种子触发器 | 改成基线迁移里的普通 INSERT：降级开关、通知模板、线下收款渠道 |
| 最后一个管理员的锁锚 | 改为 `pg_advisory_xact_lock(常量)` |
| 运行角色 | 保留「应用角色不是超级用户、不是表属主、没有 CREATE/TEMP、search_path 固定」；去掉 BYPASSRLS 和 row_security 两项检查。迁移用单独的属主角色（不是超级用户）；保留期清理函数靠函数定义上的 `SET session_replication_role = replica` 绕开只追加守卫，这个参数要超级用户才能设，所以部署时由超级用户执行一次 `GRANT SET ON PARAMETER session_replication_role TO <属主角色>`（PG15+），P7 的初始化脚本与 CI 都按这个角色跑迁移 |
| RLS 实际承担的安全目的 | 只有一条要换成普通做法保住：幂等键按操作者隔离，改为 `UNIQUE(scope, actor_id, key)`，repo 的查找、认领、完成都带 actor_id。用户之间的隔离本来就不靠 RLS，仍由 repo 的 `WHERE user_id = ?` 保证，门户侧 repo 方法一律把 userID 作为必传参数 |

### 5.2 新基线迁移

- 目录 `panel/db/migrations/`，文件形如 `00001_base.sql`（扩展、通用触发器函数）、`00002_settings.sql`、`00005_identity.sql`……按模块建成的顺序编号，每个模块一个文件（之后的增量另起文件），每个都有 `-- +goose Down`；数量与最大号以目录为准。
- 不建的表：旧栈 RESERVED-TABLES.md 登记的 21 张（该文件已随旧迁移删除）；从无写入的死表 node_templates、provisioning_runs、runtime_instances、usage_sources、usage_batches、devices；refunds、refund_requests、invoices、payment_webhook_receipts、trial_grants、quota_adjustments；order_transitions、subscription_transitions、node_transitions；audit_chain_heads、audit_chain_gate；node_request_nonces、server_request_nonces、node_enrollments、server_enrollments、node_effective_config_releases、node_identities（并入 server_identities）；sessions、refresh_tokens、quick_login_tokens；tenants。
- 不再建的库内函数：缓存纪元（00155/00156，没有消费方）、节点下发纪元、`notify_change`、审计链、幂等的 legacy 与 actor 策略、`activity_daily_compute`、`node_traffic_payload_entries`、各类 `guard_*_transition`。
- CI 对新基线跑 up → down → up（`db/migrations` 的 `TestRoundTrip` 全部回退再重做；`panel-newstack.yml` 另用 `pandora migrate` 回退一步再上）。会锁大表的 DDL 在之后的增量迁移里写明预检、`lock_timeout` 和回滚办法（新基线是空库，不涉及）。

### 5.3 库里保留什么（A 类）

| 类 | 内容 |
|---|---|
| 行级约束 | NOT NULL、CHECK（状态枚举、金额非负、订单恒等式 `payable = total − balance_applied`、`total = greatest(subtotal − discount − proration_credit, 0)`、`proration_credit` 只许 upgrade、人工单原因 ≥5 字、paid/fulfilled ⇒ paid_amount = total 且 paid_at 非空、cancelled ⇒ cancel_reason 非空、券容量、`stock_sold + stock_reserved ≤ stock_total`、`consumed_bytes ≤ granted_bytes`、佣金 `commission = trunc(trunc(base × rate_bp / 10000) × share_percent / 100)`（分级份额，未开多级时 100）、`rate_bp` 在 (0, 5000]、提现方式封闭目录、USDT 打款的流水号是交易哈希形状） |
| 唯一与外键 | 每单一笔 order_paid / balance_hold / balance_release 的部分唯一索引，late_payment、plan_change_refund 的唯一，`UNIQUE(provider, provider_payment_id)`，`UNIQUE(provider, provider_event_id)`，`UNIQUE(order, referrer)`，每人一笔在途提现的部分唯一索引，`nodes` 端口占用唯一索引等；balance_holds 与佣金三张表引用账本交易用普通外键 `txn_id → ledger_transactions(id)` |
| 追加写触发器 | 一个通用的 `deny_mutation()`，挂在 ledger_transactions、ledger_entries、subscription_events、order_reservation_events、各类预留流水、traffic_reset_logs、traffic_pack_transfers、gift_card_redemptions、referrals、referral_changes、subscription_trials、commission_transfers、commission_forfeitures、audit_events、node_config_applications、node_traffic_reports、node_metrics、revenue_report_adjustments、order_items；另有 `deny_delete()`，挂在 payment_events、commission_entries、withdrawals、late_payment_cases。运行角色同时收回这些表的 UPDATE/DELETE/TRUNCATE |
| 账本配平 | `assert_ledger_balanced` 保留为唯一的提交时（DEFERRABLE）检查：每笔交易借贷和为 0。这是钱的底线，跨行检查写不成 CHECK |
| 余额不透支 | 新增 CHECK：用户类科目的余额缓存不得为负（现在只靠 Go 判断） |
| 认证材料守卫 | server_identities 的密钥字段不可改，吊销只能 active → revoked 且不可逆 |
| 目录冻结 | 已发布的 plan_version 及其子表不可改，价格不可改（订单快照依赖它） |
| 保留期清理 | 追加写表的清理用一个 SECURITY DEFINER 函数，分批删除超过保留期的行，固定 search_path |

其余库内逻辑（预留守恒、幂等绑定、订单/订阅/意图/节点状态机、挂账形状、改套餐分录形状）搬进 Go service，用单元测试和 PG 集成测试钉住。旧的 `panel/tests/invariants.sql` 里属于 A 类的用例直接复用，其余改写成 Go 测试。

### 5.4 状态机

守卫以 SQL 条件更新为准：repo 的状态更新带上 `WHERE status = 旧状态`，影响 0 行就当并发冲突；库里只保留 `CHECK (status IN (…))`。只有代码里确实要按状态分支时（先判断当前状态能不能转、不能转回不同的错误），才在 service 里写一张转换表加纯函数 `CanTransition(from, to)`（现有：catalog 的套餐与价格、node 的节点与服务器、payment 的支付意图与挂账案、subscription、support、giftcard、promo、commission）；没有调用方的转换表不写。

佣金的两个状态机比旧代码简化：
- 佣金条目：pending → available（解冻）、pending → voided（复核作废，终态）。没有 reversed。需要人工复核的条目（同源、同源检查失败或未装配、解冻时待结科目余额不足）标 `review_required`，停在 pending、不参与自动解冻；后台在「待复核佣金」里处理（`POST /commission/entries/:id/review`，RequireAuth → RecentReauth，不挂幂等，只对 `status = 'pending' AND review_required` 的条目有效，否则 409）：
  - 通过：清 `review_required`、记 `reviewed_by` / `reviewed_at`，状态仍是 pending，`review_reason` 留作历史；之后由 `commission:settle` 照常解冻（冻结期已过的下一轮就解冻）。审计 `commission.entry_approved`，原因可选。
  - 作废：同一事务里记 `commission_voided`（借 推荐人待结佣金 / 贷 平台收入 main，按来源即这条佣金唯一），条目转 voided，写 `void_txn_id`、`void_reason`（≥5 字）与复核人、复核时间。审计 `commission.entry_voided`。作废的条目不计入任何佣金汇总与概览金额。
  - 「只计首单」口径下，作废的佣金也算「已有首单」（用户 10-13 定）：被推荐人的首单佣金作废后，他的第二单不再计佣（`RefereeHasOtherEntry` 不过滤 voided）。同一单的重放防重（`OrderHasEntries`，任何一级记过就整单不再记）同样把 voided 算在内。
  - 列表里的 `review_source` 由原因归类（same_source / source_check / underfunded / other）。underfunded（解冻时待结科目余额不足）的条目通过后仍会解冻失败、回到列表，作废也会因余额不足回 409，只能先人工核对账本。
  - 形状由 00016 的 CHECK 钉住：复核人与复核时间成对；有原因而不再待复核的必须复核过；voided 必须有冲回交易、作废原因与复核时间。
- 多级分销（后台开关，缺省关）：先按直接邀请人的比例（含单独设置）算这一单的佣金总额，再按三级份额（百分比，合计 ≤ 100，剩余不发、站点留下）逐级向零截断到分；缺的级不分，上溯防环、最多 3 级。单独比例设成 0 的人在哪一级都不拿，跳过他继续往上。每级一条条目（`UNIQUE (order_id, level)`），各自冻结、同源复核（受益人对购买人）、作废，互不影响。
- 提现：requested → approved / rejected，approved → paid。没有 reviewing、processing、failed、returned；只有打款这一步记账（commission_paid）。提现方式 `method` 是封闭目录（alipay / wechat / bank / paypal / usdt_trc20 / usdt_erc20 / usdt_bep20；迁移前的旧申请是 other，只显示），后台设白名单（缺省只开 alipay）。USDT 打款时流水号是链上交易哈希，可选记实付 USDT 数量（只记录）；面板不发起任何链上转账。
- 提现关闭（后台开关，缺省开）：
  - 门户不显示提现，申请提现回 `ErrWithdrawDisabled`。`commission:settle` 解冻时给条目挂 `auto_transfer_due`，解冻提交后再逐条在单独的事务里转入余额（先拿用户咨询锁，一笔分录同时锁可提现与余额；同手动转余额的记账路径），转失败的下一轮重试，提现重新打开后只清标记不转；`commission_transfers.entry_id` 唯一保证只转一次，审计 `commission.auto_transferred_to_balance`。关闭前已解冻的部分不自动转，由用户自己转。
  - 白名单照旧管着，所以关着提现时后台也不能把方式全部取消。

---

## 6. 钱

| # | 规则 |
|---|---|
| R1 | 库里的金额列一律 `NUMERIC(20,2)`，单位是元。全系统只有人民币（用户 2026-10-16 定，迁移 00051 删掉了所有币种列），库里与 Go 里都没有币种这一维；只有调第三方支付接口时传固定的 CNY（`payment/provider.FiatCurrency`） |
| R2 | repo 写入前断言 `d.Equal(d.Truncate(2))`（`money.Check`），不满足就报错。PostgreSQL 遇到多余小数会静默四舍五入，必须在写入前拦住；库里拦不住：`NUMERIC(20,2)` 列先舍入再查 CHECK，`CHECK (amount = round(amount, 2))` 永远成立，不要加这种假兜底 |
| R3 | 所有按比例得出的金额（百分比券、会员折扣、换套餐折算、待开始周期额度、佣金）一律**向零截断**，与现状逐分一致。唯一的例外是向用户加收的支付手续费（`payment/service/surcharge.go`，2026-10-14 定）：向上取整到分，平台不少收 |
| R4 | 只在 service 的领域计算函数里舍入，每个公式只在最后一步舍入一次；handler 只做单位换算，repo 只存不算，SQL 里不做金额算术 |
| R5 | 比值与取最小（换套餐的 min(时间比, 流量比)）用 `big.Rat` 或交叉相乘比较，不先 `Div` 出小数再比 |
| R6 | /v1 的 JSON 仍是整数分（int64）。DTO 输出 `d.Shift(2).IntPart()`，换算前断言它是整数；输入读 int64 分后用 `decimal.New(n, -2)` |
| R7 | 渠道边界：易支付的金额字符串用 `decimal.NewFromString` 解析，超过 2 位小数直接拒绝；输出用 `StringFixed(2)` |
| R8 | 非钱的数量（流量字节、配额、bp、百分比）仍用 int64 和 BIGINT。流量计费倍率从 float64 改为整数千分比 `rate_milli`，计费字节 = bytes × rate_milli / 1000，向零截断。例外：渠道手续费比例 `payment_providers.fee_percent` 是 `NUMERIC(5,2)` 的百分比（后台照 Xboard 填「2.5%」这种两位小数），Go 里是 decimal，与金额一起算，不经浮点 |
| R9 | jsonb 里不放钱：礼品卡余额奖励、奖池、兑换记录、渠道 `min_amount`、`commission.min_withdraw` 改为带类型的列或类型化设置 |
| R10 | 券面值拆成 `amount_off NUMERIC(20,2)` 和 `percent_off_bp INT` 两列，加 CHECK 恰好一个非空 |
| R11 | 账本：分录金额 > 0，配平在库里检查（5.3）；余额缓存在 Go 里同事务更新；交易 kind 加 CHECK 枚举；礼品卡赠送改记新科目 `platform_promo_expense`，不再和渠道手续费混用一个科目 |
| R12 | 金额小数位只在 `pkg/money` 一处定义；去掉写死的 `/100` |

订单减免的先后（xb-order，照 Xboard）：小计是 catalog 取到的价格档单价；减优惠券（不超过小计），再减换套餐剩余价值，得到总额；最后余额抵扣与零头免除。`discount_amount` 记券（10-16 起没有用户组专属价与会员折扣）。流量重置单例外：永远按原价收，不收券（用户 10-14 定，库约束 `orders_traffic_reset_no_discount`）。

计费周期加月用 Go 的 `AddDate`（1 月 31 日加一个月得到 3 月 3 日）。周期计算只在 Go 里做，不挪进 SQL，以免两边口径不一致。

---

## 7. 订阅

- 状态口径（生效、可救回、已停用）只在 subscription service 里定义，其他模块调它，不再各写一份 SQL。
- 现在定义了 8 个状态，Go 只写入其中 4 个（pending、active、expired，以及没有入口的 trialing）。用户已定（Q1）：只留 `active`、`expired` 两个状态加 `renewal_closed_at`，建单直接插入 active。
- 到期：`billing:expire_subscriptions` 每分钟跑一次；另外，节点会话管理器按「下一个最早到期时刻」安排一次名单重算，保证到期的用户在秒级内从节点上断开（现在就是这样）。
- 订阅拉取的限流（每个凭据每小时若干次）从 PG 计数改为 Redis 限流；`subscription_fetch_log` 仍留在 PG，作为日志。

---

## 8. 鉴权与会话

### 8.1 令牌

| 项 | 做法 |
|---|---|
| 库 | golang-jwt v5 |
| 算法 | `WithValidMethods([]string{"HS256"})`；header 带 `typ=at+jwt` 和 kid |
| 密钥 | public、admin 各一组，至少 32 字节，两组必须不同；每组可以有多把（按 kid），旧钥只验不签，用于轮换 |
| 选钥 | keyfunc 按**路由组**选本域的密钥集，再按 kid 查找；找不到就拒绝，不信任 header 里的其他字段 |
| 声明 | sub（uid）、sid、aud（public/admin）、iss（pandora-public/pandora-admin）、iat、exp、amr。去掉 tid、did、knd；重认证时间 rat 不再放在令牌里，改记在会话里 |
| 有效期 | 15 分钟（可配，1 分钟到 1 小时） |
| 校验 | `WithExpirationRequired`、`WithIssuedAt`、`WithAudience`、`WithIssuer`，leeway 为 0；exp 的边界在测试里钉住 |

### 8.2 会话（Redis）

| 键 | 类型 | 内容 | 过期 |
|---|---|---|---|
| `sess:{sid}` | hash | uid、aud、amr、created_at、last_seen、reauth_at、abs_exp、ua、ip_hash、rt_cur、rt_prev、rt_rotated_at、epoch | EXPIREAT abs_exp |
| `usess:{uid}` | set | 该用户的全部 sid | 跟随最长的会话 |
| `uepoch:{uid}` | string | 凭据纪元；改密、重置、停用、授予或取消管理员时 INCR | 不过期 |
| `ql:{sha256}` | string | 快捷登录：源 sid、uid | 60 秒，消费时 GETDEL |

- 每个请求的验证：解析 JWT（0 次往返），再用一个 Lua 脚本一次完成三件事：读会话、核对 uid/aud/abs_exp/epoch、按 5 分钟节流更新 last_seen（1 次 Redis 往返）。门户与后台鉴权都从 1 次 DB 往返变成 1 次 Redis 往返（后台不分权限，不再每请求查库）。
- 会话状态不在 PG 里留副本。登录、登出、踢人、刷新重放这些事件写进审计。
- 会话寿命：门户 30 天；后台绝对寿命 7 天、空闲 2 小时失效（Q4），空闲按 last_seen 判断。

### 8.3 refresh

| 项 | 做法 |
|---|---|
| 形态 | `<sid>.<代数>.<32 字节 base64url>`：第 g 代的值 = `HMAC(主密钥派生 InfoHMACRefresh, sid ‖ 0 ‖ 种子 ‖ 0 ‖ g)`，种子是会话建立时的 32 字节随机值（Redis 的 `rt_seed`），登录时是第 0 代。只有主密钥、或只有 Redis，都算不出任何一代；Redis 存种子的明文（单有它算不出任何一代）与当前、上一代的 SHA-256，比较用常量时间 |
| 存放 | HttpOnly、Secure、SameSite=Strict 的 cookie，Path=`/v1/auth`；public 叫 `pandora_rt`，admin 叫 `pandora_admin_rt`（admin 经 nginx 的 `proxy_cookie_path` 改成带后台前缀的路径） |
| 轮换 | `POST /v1/auth/refresh` 拿当前代来就换成下一代：`rt_prev ← rt_cur`、`rt_cur ← 第 g+1 代`，Lua 原子 CAS |
| 宽限 | 30 秒内拿 rt_prev 来的请求（多标签页同时刷新，或轮换的响应没送到浏览器：关页、F5、断网、前端超时放弃）：不改任何状态，发新的 access，并把当前那一枚 cookie 原样再发一遍（由上一代的代数重算出来，Redis 里不存明文）。偷到上一枚的人在宽限内拿到的是与合法用户同一枚 |
| 重放 | 先核真伪：值不是本服务给这个 sid 这一代签发的，只回 401，不吊销——sid 不保密（JWT 明文、审计、会话列表），按「对不上就吊销」任何拿到 sid 的人都能踢掉别人。真值里：超出宽限还拿上一代、或拿更早的任一代（会话已被别人往前轮换过，哪怕连换了几次）：吊销整个会话，审计记 `session.refresh_reuse`（记 anonymous，会话主人放资源），回 401。所以同一枚落在两个人手里，谁先轮换，另一方过了宽限再用（或对方又轮换过一次后再用）就判重放；宽限内再用只会拿回同一枚。退出（logout）凭本会话任一代真值都吊销整条会话 |
| CSRF | cookie 只在 refresh 和 logout 两个接口上读；SameSite=Strict，再加 Go 标准库的 `http.CrossOriginProtection` 做来源检查。下发 cookie 的登录、快捷登录也挂同一个来源检查（防登录 CSRF：跨站 text/plain 表单能拼出合法 JSON，把受害者浏览器登进攻击者账号） |
| 刷新不续 rat | 新 access 沿用会话里的 amr；重认证时间只由 reauth 接口改写 |

### 8.4 吊销

| 场景 | 做法 |
|---|---|
| 登出 | DEL `sess:{sid}`、SREM `usess`；清 cookie；审计 |
| 改密、重置、停用、授予或取消管理员 | 业务事务里先在 Redis 吊销会话（Redis 失败就回滚事务，回 503）；提交后再扫一遍，防止提交前新建的会话漏网；INCR `uepoch:{uid}`，堵住登录与改密之间的竞态（登录建会话前比对纪元） |
| 门户改密 | 保留当前会话，吊销其余会话（产品语义不变） |
| SSE | 吊销时向 `rt:sess:{sid}` 发布消息，SSE 处理器订阅这个频道，收到就关流 |

### 8.5 Redis 不可用

鉴权、刷新、登录一律 fail closed，回 503 `service_unavailable`，不回 401（回 401 会让前端清掉令牌、踢回登录页）。鉴权使用的 go-redis 客户端打开 `ContextTimeoutEnabled`，读写、拨号、池等待的超时都设在 250–500ms。

### 8.6 保留的语义

- public 与 admin 两个域互不相通；管理员不能登录门户（403，提示去后台登录入口）；不是管理员的账号（含被取消的）登后台时，返回与口令错误相同的 401，也计失败次数（IAM-006）；用户不存在时用 DummyVerify 对齐耗时。
- Argon2id 参数不变，事务外计算哈希，public 与 admin 各一个并发闸。
- 重认证窗口 15 分钟，排在幂等之前；reauth 接口改写会话里的 reauth_at（现在不写），并且按 audience 校验会话（现在不校验）。
- 登录限流改为 Strict（Redis 故障时回 503）；同一账号 15 分钟内失败 10 次暂停 15 分钟（Q7），计数放 Redis，按账号跨两个域共用（`lf:{uid 或邮箱哈希}`）；先占名额再验口令（并发请求不能绕过上限），成功清零，结论不明（繁忙、内部错）退回名额。
- 登录失败、刷新重放这类失败事件的审计记 anonymous：被撞账号放资源（user），audience 放 data，不把它记成操作者。
- 后台空闲 2 小时：服务端按 last_seen 判断；后台页面有定时轮询，所以前端另记用户操作，2 小时无操作主动登出（服务端空闲判断兜底关掉的标签页）。

### 8.7 前端要改的

| 位置 | 改什么 |
|---|---|
| `core/api.ts` | 收到 401 时，先单飞调用一次 refresh（跨标签页用 `navigator.locks`，拿到锁后先看别的标签页是否已经刷新过），成功就把原请求重放一次；刷新失败才走 sessionLost |
| `core/api.ts` | refresh、logout 两个请求用 `credentials:'same-origin'`，其余请求仍用 omit |
| 登录页、快捷登录 | 只读 access_token；响应体里不再有 refresh_token |
| `openStream` | 断流后用新令牌重连 |
| `dev/mock-api.ts` 及测试 | 模拟 refresh 接口；补「刷新单飞」「只重放一次」「刷新失败清令牌」三组用例 |

---

## 9. 后台权限

后台权限只分有和没有（用户 2026-10-12 定，Q8）：没有角色分级、权限码、临时提权，管理员之间对等。

- 表：只有 `admins(user_id PK → users ON DELETE RESTRICT（删账号前先取消管理员）, granted_by → users ON DELETE SET NULL, created_at)`，属 auth。「管理员」= 在这张表里且 `users.status = 'active'`。
- 登录：后台登录只接受管理员；不是管理员与口令错完全一样（401，计失败次数，IAM-006）。管理员用正确口令登门户回 403。
- 路由：后台所有业务路由只挂 `RequireAuth`（后台引擎上有效的后台会话就是管理员），不再有缺权限回 404 这一层，也不每请求查库。`app` 的 `TestAdminRoutesRequireLogin` 匿名打遍后台路由（登录、续期、登出、探活除外），漏挂即红。
- 续期兜底：后台 refresh 时再查一次「在名单里且 active」，不是就删会话回 401。吊销万一漏了（如提交后补扫失败），最坏窗口也只是一个 access 寿命（15 分钟）。
- 授予与取消只有 `pandora admin create / grant / revoke`（幂等：已是 / 已不是管理员时直接成功、不写审计），审计动作 `admin.admin_granted` / `admin.admin_revoked`（10-14 起；之前叫 `adminctl.*`，开发库里的旧行在访问记录里归「其他」，没有生产数据，不做数据迁移）。授予时同事务吊销门户会话并推进纪元；取消时同事务吊销后台会话，提交后再补扫一遍，所以取消在下一个请求就生效。
- 管理员集合的所有变动（授予、取消、停用或封禁管理员）先取同一把事务级咨询锁；取消或停用后没有可登录的管理员时拒绝（409）：取消是先查后删，被拒时什么都没改。
- identity 经 `StaffGuard.IsStaff`（在名单里，不看状态）给管理员定 12 位口令、拦门户自助找回密码；后台替人改状态、重置口令不做越级检查，只保留「不能对自己」与最后一个管理员保护。
- `pandora admin reset-password` 成功后清掉该账号的登录失败计数，运维重置口令后立刻能登。

---

## 10. HTTP 约定

| 项 | 做法 |
|---|---|
| 框架 | gin。public 和 admin 各一个 `gin.Engine`；中间件链：reqid → 访问日志 → 恢复 → 安全头 → 超时 → 鉴权 → 域守卫 → 限流 → 路由级（登录要求、重认证、开关、幂等） |
| req_id | 接受合法 UUID 形式的 `X-Request-ID`，否则生成 UUIDv7；写进 ctx、响应头、zap 字段、错误信封、gRPC metadata（`x-request-id`）、asynq 任务载荷（`req_id`）、审计行 |
| 成功响应 | 直接返回 DTO（与现在相同，不包信封） |
| 错误 | 一个 `errs.Error{Code, Status, Message, Fields}`。service 返回它或领域错误，handler 用 `c.Error(err)` 交给错误中间件统一写 `{"error":{code,message,fields?,request_id?}}`。未知错误一律回 500 `internal_error`，原因只写日志。Go 的码表与前端的 `SERVER_ERROR_CODES` 由 `errs` 包的 `TestServerErrorCodesMatchFrontend` 对齐 |
| DTO | 每个接口单独定义 `XxxRequest` / `XxxResponse`，放在 handler 包里；不把 model 或 service 结构直接序列化出去，也不把请求体直接解码进 service 的输入类型。JSON 字段名和形状与现在一致 |
| 校验 | gin binding（go-playground/validator v10）做格式校验，失败回 422 `validation_failed`，`fields` 写中文提示；业务校验在 service 里做 |
| 请求体 | 上限 1 MiB；`DisallowUnknownFields` |
| 分页 | `limit` / `offset`，统一由 `pkg/pagination.Parse(c, 缺省值, 上限)` 解析；各接口的缺省值和上限保持现状 |
| 幂等 | 中间件只读 `Idempotency-Key` 头，调 idempotency service 认领；需要在业务事务内完成的接口（下单、续费、换套餐、充值、流量包、工单等），service 在同一个事务里完成认领，并绑定到订单。重放规则、409 两种码、租约 5 分钟都不变；新增 `retention:idempotency` 清理任务 |
| 限流 | go-redis/redis_rate（GCRA）。维度保持现状；普通层 Redis 故障时放行，Strict 层回 503；拒绝回 429 并带 `Retry-After`。门户全局层有 IP 与 /24 两个维度，比现在多 1 次 Redis 往返，接受这个代价，换来不再维护自写的 Lua |
| 开关 | feature_switches 进程内缓存 3 秒，变更后经 Redis 失效；只读模式（AdminWritesGate）语义不变 |
| SSE | 门户与后台各一条 `GET /v1/events`（`retry`、25 秒心跳）。P6 实现：事件只说「什么变了」（topic 加定位信息，如 `orders.changed`、`ticket.updated`），前端收到后自己拉；由各属主模块在事务提交后经 Redis 发布。频道去掉租户段：`rt:public`、`rt:user:{id}`、`rt:admin`（工单事件按工单主人发到用户频道，不单设 `rt:ticket:{id}`）；会话吊销经 `rt:sess:{sid}` 关流，连接寿命不超过访问令牌 |
| 订阅链接 | `GET /{prefix}/{token}` 管线不变（格式判断、诱饵 404、响应头）；渲染逻辑从 handler 挪进 subscription service |
| 访问日志 | 只记路由模板（`c.FullPath()`）、状态码、耗时、req_id。设计里的「每个请求的 DB 和 Redis 往返次数」（GORM 回调、go-redis hook）还没有做，放进 P8 第一轮（[perf-test-plan.md](perf-test-plan.md)） |

handler 里现在的业务逻辑（第 4 节附表：公告状态机、访问日志的 IP 哈希与合并分页、节点安装命令拼装、处理器里生成 Reality 密钥、slugify 两份重复实现、`[]map[string]any` 透传、CSV 里用浮点表示钱等）随模块迁移挪进 service。

---

## 11. 节点通道（gRPC + mTLS）

### 11.1 身份与证书

| 项 | 做法 |
|---|---|
| 身份单位 | 一台机器（实例）一个有效身份，存于 server_identities（按服务器加实例号）；一个服务器可有多台机器用同一份配置同时接入（server_instances，主实例 id 等于服务器 id）；节点（入站）挂在服务器下 |
| CA | 面板自带一个 ECDSA P-256 根 CA，私钥用 HKDF 派生的加密子密钥封存后存库；同一个 CA 签发 gRPC 服务端证书 |
| 安装命令 | 带一次性令牌和 CA 公钥的 SHA-256 指纹（与 kubeadm 的 `--discovery-token-ca-cert-hash` 同一种做法）；节点首次连接时用指纹校验服务端证书链 |
| 接入 | `Enroll(token, CSR, request_id, 主机信息)`：只要求服务端 TLS，不要求客户端证书。令牌只存哈希、单次有效、TTL 20 分钟（沿用 bootstrap_tokens）；成功后回客户端证书和 CA bundle。request_id 用于崩溃后重试（同一个 request_id 重复调用返回同一张证书） |
| 客户端证书 | 有效期 30 天，URI SAN 为 `spiffe://pandora/server/<id>`；剩余不到 10 天时在会话内续期，每次续期生成新私钥 |
| 吊销 | 身份置为 revoked 后，立即关闭该身份的在途流；每次建流都查库确认身份有效，因此吊销立刻生效，不需要 CRL 或 OCSP |
| 过期 | 离线超过 30 天、证书已经过期的：节点继续用磁盘缓存服务现有用户（与现在相同），但连不上面板，要在后台生成新令牌重新接入 |
| 安装证据 | Hello 里带 agent_version 和 binary_sha256，面板记录下来，与当前发布版本不一致时在后台提示。这是节点自报的数据，原来的「两阶段 commit 拒绝」也只是自报，从来不是安全控制，所以改成提示 |
| 离线发布密钥 | ed25519，签发布清单 `pdnd-manifest.json`；公钥 `go:embed` 进 pdnd（`pdnd/upgrade/keys/*.pub`），私钥只在维护者的密码管理器与 GitHub environment `release-signing` 的 secret 里，不在面板、不在仓库。节点在线升级见 11.6 |

### 11.2 proto

定稿在 `proto/pandora/node/v1/node.proto`（buf v2，lint 用 STANDARD，所以服务名带 Service 后缀、流消息叫 SessionRequest / SessionResponse）：

- `EnrollmentService.Enroll(EnrollRequest) → EnrollResponse`：服务端 TLS，令牌 + CSR（DER）+ request_id + 主机信息，回 server_id、客户端证书链、CA。
- `ControlService.Session(stream SessionRequest) → stream SessionResponse`：mTLS 双向流。
  - 节点发：Hello（版本、二进制摘要、build_serial、能力、主机信息、各节点已应用的配置摘要与名单版本、上一次升级的结局）、Heartbeat（整数口径的机器指标 + 各节点运行状态）、TrafficReport（report_id + 按节点、uid 的增量）、OnlineIPs、ConfigAck（按节点、按配置摘要）、UsersAck、RenewRequest、UpgradeReport。
  - 面板发：Welcome、ServerConfig（这台服务器全部节点的全量配置，每个节点一份 JSON 配置文档 + 摘要）、UsersFull（按 500 人分块，一块编码后不到 32 KB）、UsersDelta、TrafficAck、Certificate、Command（reconnect / tombstone / upgrade）。
- 名单里的用户号 `uid` 是 `subscriptions.node_uid`（bigint），代理身份是 `proxy_uuid`。
- 节点配置是 JSON 文档而不是逐协议的消息：协议种类多、字段各异，文档形状由面板 node 模块的配置组装与 pdnd `node/config_apply.go` 共同约定。

生成的代码放进单独的 Go module `nodeapi/`（`github.com/aegispanel/nodeapi`），panel 和 pdnd 都用 replace 引用。插件用 `go run` 按固定版本取（`proto/buf.gen.yaml`），不走 BSR 远程插件。CI（`.github/workflows/nodeapi.yml`）检查 lint、格式、`buf generate` 之后没有差异，并对上一次提交跑 `buf breaking`。

### 11.3 会话语义

| 项 | 做法 |
|---|---|
| 建流 | 拦截器从客户端证书取 server_id，查库确认身份有效；同一身份的新流一到，就关闭旧流（supersede） |
| 对齐 | Hello 报告已应用的配置版本和各节点的名单版本；面板比较后，相同就不发，不同就发全量（xDS 的 initial_resource_versions 思路） |
| 名单版本 | 沿用内容哈希 `u1-<hex>`。增量只在面板确知节点处于 from 版本时发送，否则发全量。全量按 500 个用户一块分块发送（一块编码后不到 32 KB，不占 gRPC 1 MB 一档的发送缓冲），发一块才转一块 |
| 背压 | 每个会话一个有界发送队列；配置和全量名单只保留最新一份；队列满了就断流，让节点重连后重新对齐 |
| 流量 | report_id 必填（一份报告含这台服务器各节点的条目）；面板在 `UNIQUE(server_id, report_id)` 下落库，提交后发 TrafficAck；同一个 id 内容不同就报错。节点在收到 ack 之前保留这一批，重连后按原 id 重发。缓冲只在内存里，进程崩溃最多丢一个节拍（60 秒），落盘放到换栈之后再评估 |
| 在线 IP | 只接受该服务器所服务用户的条目（现在不过滤） |
| 心跳 | gRPC keepalive 30 秒 ping、10 秒超时；应用层 Heartbeat 30 秒一次，带指标；「在线」= 有活动的流，最后心跳时间用于展示 |
| 重连 | 全抖动指数退避，1 秒起，封顶 30 秒；面板重启前给每个会话发 reconnect 提示，错峰重连 |
| 下发时效 | 由变更通知驱动，目标是秒级送达（与现在 SSE 连着时相同）。通知丢了，有纪元比对兜底（第 13 节） |
| req_id | 每条流在 metadata 带 `x-request-id`；流内消息带 seq |

### 11.4 网络

gRPC 端口（:9443）直接对外，由面板进程自己终结 mTLS，不经 nginx（经 nginx 终结的话，信任链会断在 nginx）。nginx 里节点相关的 HTTP location 全部删除；`/pdnd/*` 安装包仍由 public 提供。备用通道的网络口径见 11.7。

### 11.7 三条通道互备（2026-11-09）

目的：节点到面板原来只有 gRPC 一条路，被封、被 QoS 就只能靠磁盘缓存撑着。现在同一条会话可以走 gRPC、WebSocket、HTTPS 长轮询三种传输，面板决定优先序，一条坏了节点自动换下一条。

| 项 | 做法 |
|---|---|
| 线格式 | 不变：三条通道搬同一套 `SessionRequest` / `SessionResponse`。WebSocket 与 HTTPS 用 `nodeapi/framing`（1 字节种类 + 4 字节大端长度 + protobuf；结束一帧状态：2 字节码 + 原因，码表对应面板 `wire.Code`）。`Hello.transport` 报本条流走的通道，`Welcome.transport_policy` 下发优先序 |
| 面板监听 | gRPC :9443 不动；新 TLS 监听 `grpc.node.channel_addr`（缺省 :9444）同时承载 WebSocket（`/pandora/node/v1/ws/session`、`/ws/enroll`）与 HTTPS（`/enroll`、`/poll/{open,send,recv,close}`，头 `X-Pandora-Session`）。两个端口才有「一个被封另一个还在」的意义；安装器放行 9444 |
| 面板侧结构 | 业务在传输无关的 `module/node/wire`（Driver.Run、Enroll、ServerTLS、AuthorizeTLS），`grpc/` 与 `channel/` 只做握手、取证书、帧与错误翻译；会话层、对齐、纪元推送、Tombstone 全部复用，一台实例同一时刻仍只有一条会话 |
| 鉴权 | 不降级：三条通道都验同一张 CA 签的客户端证书。gRPC、HTTPS 由面板进程终结外层 mTLS（直连，不经 CDN）；WebSocket 在帧内再跑一层 TLS 1.3 + 客户端证书（内层 mTLS），外层可以经 Cloudflare 终结（节点配置 `wscdn=<通信域名>`，外层按系统根验域名），CDN 只见密文，身份与 gRPC 同一套 |
| 优先序 | settings `node.transport_order`（后台「域名分工」卡「节点主用通道」下拉，缺省 grpc → websocket → https），建流时放进 Welcome；节点落盘 `transport.json`，面板不可达时也按上次的顺序试 |
| 节点切换 | 同一条通道连续 2 条流拿不到 Welcome 就换下一条配置了地址的通道（退避不复位）；在备用通道上稳定后每 10 分钟探一次优先通道，探通就断掉当前流、立刻在优先通道上重建（一次 Hello 对齐，代价小） |
| 身份失效 | gRPC：PermissionDenied + trailer `x-pandora-reenroll: required`；帧通道：状态码 `CodeReenroll`（HTTPS 另加头 `X-Pandora-Reenroll: required`）。节点统一成 `errReenrollRequired`，与 Tombstone 同样停止重连 |
| 接入 | 安装命令带 `--channel 'ws=<host:9444>,https=<host:9444>'`（`InstallTarget.ChannelPort`），写进 `config.json` 的 `panel.channels`；gRPC 接入失败依次经 HTTPS、WebSocket 接入，同一 request_id，CA 指纹三条路都验 |
| 后台 | 服务器 DTO 与机器列表带 `transport`，副标题显示「经 gRPC / WebSocket / HTTPS 轮询」 |
| 不做 | gRPC-Web、多通道同时在线做负载分担、改线格式、HTTPS 经 CDN |

### 11.5 pdnd 端

删除 `panel/client.go`（UniProxy）、`signed.go`、`stream.go`（SSE）、`config_key_transition.go`、`effective_release.go`、`bindingcontract`；重写 `enrollment.go` 为 Enroll（保留崩溃安全日志的思路）；新写会话客户端。`node.go` 主循环改为消费会话消息，保留单 goroutine 不变式；`report.go` 改为由 ack 驱动；`users.go` 保留 diff 和「先删后加」，入口改为 proto 消息；`config_apply.go` 保留应用、回滚和坏版本台账，去掉验签。config.json 去掉 token、signed_required，加上证书路径。

入站证书（2026-10-20）：带证书的协议可选「自动申请」（协议配置 `cert_mode=acme`）。面板在配置文档里写 `cert_identifier`（SNI，没有就用节点地址），pdnd 的 `certs` 包按它用 lego 向 Let's Encrypt 申请（HTTP-01，80 端口；IP 用 shortlived 档）、按 ARI 续期，证书与账户落在 `<cache_dir>/acme/`；内核每次握手经 `core.CertSource` 取证书，续期不断连。证书没到时编排层不碰内核，按装失败报 `cert_pending`，证书一到立即重装；状态随心跳 `NodeRuntime.cert` 报给面板，落在 `nodes.cert_*`（迁移 00061）。面板不签发、不下发证书，私钥不离开节点机。详见 `docs/node-certificates.md`。

### 11.6 节点在线升级

信任根是 pdnd 二进制里内置的发版公钥：面板被攻破时最多能改配置、不能在节点上执行代码，升级之后也一样。面板给的清单、签名、下载地址都只当搬运工，面板不验签。

| 项 | 做法 |
|---|---|
| 发布清单 | `pdnd-dist/pdnd-manifest.json`：`{schema:1, version, serial, artifacts:{"linux-<arch>":{file, sha256}}}`，原字节即签名对象。serial = 发版提交的提交时间，同值经 `-X main.buildSerial` 编进 pdnd；dev 构建为 0，不接受任何升级 |
| 签名 | `pdnd-manifest.json.sig`：`{key_id, sig}`，ed25519 对清单原字节签名，`key_id = hex(sha256(公钥))[:16]`。`release.yml` 在 environment `release-signing` 里用 secret `PDND_SIGNING_KEY` 经 `go run ./release/signmanifest` 签；推标签发版时没有这个 secret 就失败。两个文件都进 SHA256SUMS |
| 公钥 | `pdnd/upgrade/keys/*.pub`，每文件一行 base64，`go:embed`；可同时放两把做轮换。目录里没有公钥的构建一律 `signature_invalid` |
| 只升不降 | 清单 serial 必须大于本机 build_serial；本地自动回退只用 `.prev`，不经面板指令 |
| 能力协商 | pdnd 在发布构建、内置公钥非空、二进制在 `/usr/local/bin/pandora-native`、root 助手的 path 单元已装时才声明 `upgrade_v1`；面板只对协商出这项的会话下发 `Command.upgrade` |
| 节点进程 | 验签 → 解析 → 本机架构 → serial → 下载（https，5 分钟、128 MiB）→ 核摘要，暂存到 `/var/lib/pandora-native/upgrade/`，最后写 `request`；回 STAGED 或 FAILED + 原因码 |
| root 助手 | `pandora-native-upgrade.path` 触发 `pandora-native upgrade-apply`：把暂存件以 O_NOFOLLOW、只认普通文件、有上限的方式拷进 root 0700 工作区再用自己内置的公钥与 build_serial 验一遍；留 `.prev`、换上新版、重启，在确认时限（面板给 180 秒）内等新进程拿到 Welcome 后写的 `healthy`，等不到就装回 `.prev`（ROLLED_BACK + `confirm_timeout`）。被打断后（含确认窗口里整机重启）由 `.prev` 跑助手、按当前二进制摘要续做，不来回循环：那时装着的新版可能一启动就崩 |
| 结局 | 失败与回退写结果文件，经 Hello 的 `last_upgrade` 或会话里的 UpgradeReport 报给面板。成功不靠回报：面板看新 Hello 的 binary_sha256 等于目标 |
| 原因码 | `download_failed`、`sha256_mismatch`、`signature_invalid`、`manifest_invalid`、`serial_not_newer`、`busy`、`apply_failed`、`confirm_timeout`、`rollback_failed`，两端同一张表 |

密钥生成、轮换与手动回退见 `panel/deploy/RUNBOOK.md`「节点在线升级与签名密钥」。

---

## 12. 后台任务（asynq）

- Scheduler 只在 worker 里跑一份。周期任务都带 `asynq.Unique`（略短于周期），`MaxRetry(0)`：下一个周期就是重试。
- 队列：`critical`（钱、订阅状态）、`default`、`low`（清理、汇总），按优先级加权。
- 各任务的周期在 cron 表达式里把分钟错开，代替原来的 loopPacer 抖动。
- 每个任务的载荷带 req_id；处理器里先把 req_id 放进 ctx 和 zap 字段。

| 任务 | 调度 | 超时 | 队列 |
|---|---|---|---|
| `order:expire_reservations` | `@every 30s` | 20s | critical |
| `payment:query_patrol` | `@every 1m` | 50s | critical |
| `subscription:expire` | `@every 1m` | 1m | critical |
| `subscription:roll_quota` | `@every 10m` | 1m | critical |
| `commission:settle` | `7 * * * *` | 1m | critical |
| `notify:scan` | `@every 5m` | 2m | default |
| `notify:dispatch` | `@every 30s`，业务提交后也入队（TaskID 按秒分桶去重） | 4m | default |
| `plugin:dispatch` | `@every 1m`，emit 后也入队 | 4m | low |
| `support:escalate_sla` | `*/5 * * * *` | 30s | default |
| `support:auto_close` | `2-59/10 * * * *`（后台开了自动关闭才做事） | 30s | default |
| `support:attachments_sweep` | `7-59/10 * * * *`（工单图片对账与字节表体积观测） | 60s | default |
| `notify:publish_announcements` | `@every 1m` | 20s | default |
| `report:activity_daily` | `*/10 * * * *` | 2m | low |
| `report:integrity` | `19,49 * * * *`（数据巡检：逐项跑属主的只读检查、写 integrity_checks，变坏时往管理员群组告警，见 RUNBOOK 第 16 章） | 5m | low |
| `devices:strict` | `@every 1m`（strict 设备数限制：周期重判在线设备超限的订阅，从名单里摘掉或放回） | 30s | low |
| `identity:generate_users` | 建 job 的事务提交后入队，TaskID = `gen_users:<job_id>` | 10m | default |
| `retention:<模块>` | 每天一次，UTC 03:40–03:59 各占一分钟（分钟表见 `.claude/rules/panel-app.md`「每日任务分钟表」），分批删到删完或到批数上限 | 5–10m | low |
| `reconcile:user_generation` | `@every 1m`，把 queued 或租约过期的 job 重新入队 | 30s | low |
| `node:upgrade_watch` | `@every 1m`（节点在线升级：过了 deadline 还没结束的任务记 timed_out，见 RUNBOOK 第 17 章） | 30s | low |
| `node:defense_publish` / `node:defense_decide` / `node:crowdsec_sync` / `node:defense_alerts` / `node:defense_daily` | 防御体系（DEF-401～702，4.5b 起注册在 security，任务名不变）：规则包编译签发每分钟、决策引擎每 5 分钟、CrowdSec 决定流同步每分钟、防御告警评估每分钟、按天汇总每小时（见 `docs/node-defense/`、RUNBOOK 第 18 章） | 1–2m | low |

- 节点流量的小时汇总在入账时同事务写入（`node_traffic_hourly`、`node_user_traffic_hourly`），不设设计里的 `node:traffic_rollup` 任务。
- 保留期清理覆盖的表：原有的 node_metrics、node_traffic_reports、各级流量汇总、node_alive_ips、subscription_fetch_log、activity_daily；新补的 idempotency_keys、registration_sessions、verification_codes、plugin_hook_deliveries、user_generation_jobs（结果清除后 N 天删行）、notification_deliveries、telegram_ticket_messages（与投递记录同保留期）、admin_alerts（按最近一次触发留 180 天）。各表的保留期按第 18 节 Q5。
- 「支付开通后发通知」改为在开通的事务里直接写 delivery，不再靠 `ScanPaidOrders` 回看 2 小时（扫描器停机超过 2 小时会漏发）。
- 留在 serve 里、不进 asynq 的：心跳合并、节点会话、SSE hub。删除的：nonce 清理、epoch LISTEN、节点存活巡检（会话在不在就是在线状态）。

---

## 13. 事件、纪元与缓存

| 项 | 做法 |
|---|---|
| 发布时机 | service 用 `tx.AfterCommit` 登记，事务提交后才发布；回滚就不发 |
| 合并 | 一个事务里改了很多行，提交后只发一次（AfterCommit 按键去重） |
| 门户与后台实时推送 | Redis pub/sub `rt:*`，事件带 user_id，由 hub 路由。serve 和 worker 都直接发布，不再经过 PG NOTIFY |
| 节点下发 | 改了名单相关数据（订阅、配额、流量包、用户状态、权限组、用户组、节点配置、服务器）的属主 service，调 `node.Service.MarkUsersChanged(ctx, scope)` 或 `MarkConfigChanged`；提交后 `INCR node:users_epoch` 再 PUBLISH。会话管理器收到通知就重算；另外每 5 秒读一次纪元值，与上次不同也重算。所以丢一条 pub/sub 最多晚 5 秒，Redis 断开时同样退回 5 秒比对（读不到纪元就每 15 秒全量比对一次） |
| 名单重算的成本 | 按「服务器 × 名单内容哈希」共享编码，一次变更每个版本只编码一次 |
| 进程内缓存 | 键会随输入增长的多键缓存用 `hashicorp/golang-lru/v2/expirable`（有上限、按最近最少使用淘汰）：IP 归属地（`internal/pkg/geoip`，不过期）、订阅线路微缓存（node `delivery_cache.go`，5 秒，加 `golang.org/x/sync/singleflight` 合并同键未命中）。键固定且很少的缓存保留手写的「值 + 锁 / 原子指针」：settings 降级开关、订阅路径前缀、pdnd 产物摘要 |
| 手工改库 | 不再有触发器兜底。手工 SQL 改了名单相关的表，要等下一次纪元变化或 15 秒全量比对；运维文档写明这一点 |

---

## 14. 配置、日志、加密

### 14.1 配置

- viper：先读 `/etc/pandora/config.yaml`（root:pandora，0640），再用 `PANDORA_` 前缀的环境变量覆盖（`SetEnvKeyReplacer(".", "_")`）。
- 秘密只能来自环境变量（systemd `EnvironmentFile=`，0600），或者 `*_FILE` 指向的 0600 文件；放在配置文件里会启动失败。
- 启动时 Unmarshal 进结构体，再统一 `Validate()`。现有的校验规则（长度、两个 JWT 密钥不同、生产环境禁用某些项、pprof 只能回环）原样搬过去。
- 段落（以 `panel/internal/pkg/config/config.go` 为准）：`env`、`public_base_url`、`http.public`、`http.admin`、`grpc.node`、`database`（另有 `migration_url`，只在 migrate 时读）、`redis`、`worker`、`auth`、`ratelimit`、`secrets`、`log`、`subscription.singbox`、`pdnd`、`backup`、`geoip`。设计里的 `node`、`acme` 段没有做（面板不签发节点入站证书；自动申请在节点端做，见 `docs/node-certificates.md`）。
- `env` 缺省为 `production`（失败即关闭）：注册、找回回显 `dev_code`，以及开发格式的日志，只在显式设成 `development` 或 `test` 时打开；CI 与本地开发显式设 `PANDORA_ENV=development`。
- 只有部署脚本用的变量（POSTGRES_*、后台路径前缀、告警 Telegram、备份钩子、迁移连接串）放在 `/etc/pandora/deploy.env`（root 0600）给脚本读，不进应用配置；服务的秘密放 `/etc/pandora/secrets.env`。

### 14.2 日志

- zap，生产环境输出 JSON，开发环境输出 console。文件经 lumberjack 写到 `/var/log/pandora/{serve,worker}.log`（systemd 单元用 `PANDORA_LOG_FILE` 指定），自己滚动；logrotate 不再匹配这两个文件，避免和 copytruncate 冲突（`deploy/logrotate-pandora` 只转巡检的 `health.log`）。
- 脱敏：包装一个 `zapcore.Core`，按现有的键名表脱敏（password、secret、token、cookie、authorization、credential、private_key、api_key、session_id、verification_code、otp、seed、card、cvv、signature、phc 等）。
- 固定字段：req_id、route（模板）、uid（有就记）、module。`StripURL`（把 URL 截成 scheme://host 再写日志）保留。

### 14.3 加密

| 用途 | 子密钥（HKDF-SHA256，info 串） |
|---|---|
| 封存（AES-256-GCM，密文头带 key id） | `pandora/seal/v1` |
| IP、标识的 HMAC 哈希 | `pandora/hmac/ip/v1`、`pandora/hmac/identity/v1` |
| 订阅审计盐、通知收件人盐 | `pandora/hmac/sub-audit/v1`、`pandora/hmac/notify/v1` |
| 礼品卡卡密的 HMAC（码表只存它与掩码） | `pandora/hmac/giftcard/v1` |
| 幂等请求指纹（落库的 method、target、请求体摘要） | `pandora/hmac/idempotency/v1` |
| 节点设备标识的 HMAC | `pandora/hmac/node-device/v1` |
| 面板 CA 私钥封存 | `pandora/node-ca/key/v1`（node 模块） |
| Shadowsocks 2022 节点的服务端身份密钥（不存库，按节点派生） | `pandora/ss2022/server-psk/v1`，info 后接 0x00、方法名、0x00、节点 id 的 16 字节（node 模块 `service/ss2022.go`） |
| 插件钩子签名 | 每个钩子自己的密钥（不变） |

被封存的数据：渠道凭据、面板 CA 私钥、批量建用户的结果、提现收款信息。原来的 `Envelope` 没有 DEK，名不副实，改名为 `Sealer`。

---

## 15. 部署改动（P7 已做）

| 项 | 改法 |
|---|---|
| 二进制 | 6 个 `aegis-*` 合成 `/opt/pandora/bin/pandora` |
| systemd | `pandora-serve.service`、`pandora-worker.service`，各自设 MemoryMax 和 GOMEMLIMIT；以专用用户 `pandora` 运行（服务本身不需要 root）。备份和面板自身的 TLS 续期仍由 root 的 timer 执行 |
| Redis | 装发行版的 redis-server（要求 6.0 以上）；`maxmemory-policy noeviction`、`appendonly yes`、`appendfsync everysec`、不做 RDB 快照；maxmemory 起步 256 MB；FLUSHALL 和 FLUSHDB 继续禁用；VALKEY_* 改名为 REDIS_* |
| 迁移 | 安装和升级时以属主角色 `pandora_owner` 执行 `pandora migrate up`，之后由 `configure-app-role.sql` 收窄运行角色 `pandora_app` 的权限；迁移失败不起服务 |
| nginx | public 和 admin 部分基本不变；新增 refresh 接口的独立限流 zone；删除节点相关的 HTTP location；admin cookie 的 `proxy_cookie_path` |
| 端口 | 9003 换成 gRPC 端口（缺省 9443，对外开放；安装器在 ufw / firewalld 上放行 80、443、9443） |
| 健康检查 | 服务名、端口改掉；检查 worker 存活（asynq 心跳）；`pandora-health.timer` 跑 `deploy/healthcheck.sh` |
| 备份 | pg_dump 流程不变；Redis 不进备份（会话丢了只需重新登录，任务丢了靠对账补） |

---

## 16. 测试与 CI

| 层 | 做法 | 在哪跑 |
|---|---|---|
| 纯函数 | 金额公式（F1–F11）、状态机转换表、令牌校验、限流维度、proto 编解码；现有的纯 Go 单测（purchase/balance、money、epay、plan_change_preview 等）原样搬过去，把期望值换算成元 | 本机、CI |
| repo 与 service | 连真实的 PG 18，每个测试一个事务、结束后回滚，或者每个包一个模板库；Redis 用 miniredis 跑单测，集成测试连真实 Redis | CI（本机没有 docker，跳过的不算通过） |
| 迁移 | 新基线 up → down → up；对照 Go 常量检查种子数据（开关、通知模板） | CI |
| 契约 | 错误码表对齐前端；`buf breaking`；指标、设备键、端口声明三项跨 module 对照，改成比较 proto 字段 | CI |
| 黑盒 | `panel/tests/*.sh` 的 e2e（下单、回调重放 10 次只记一笔账、易支付签名与篡改、到期与续费、后台、风控）把目标从旧二进制改成新二进制；只要 /v1 的 JSON 形状不变，就能直接跑 | CI |
| 节点 | 重写 nodesim 和 acceptancepanel 为 gRPC 客户端和服务端；保留「200 用户、5 节点、60 秒，零 5xx」「面板挂掉时用磁盘缓存冷启」「SIGTERM 收尾」等判据；真机矩阵用 node-e2e skill | CI、测试机 |
| 浏览器 | Playwright 购买、余额、礼品卡、到期路径 | CI |
| lint | golangci-lint：depguard（第 3.2 节）、errcheck、govet、staticcheck、gosec、bodyclose、sqlclosecheck、contextcheck | 本机、CI |

旧代码里扫描源码和 SQL 文本的契约测试（`*_contract_test.go`、`handler_sql_guard_test.go`、cmd 契约测试等）随旧代码在 P7 删除，不迁移。

---

## 17. 分步计划与完成标准

| 步 | 内容 | 完成标准 |
|---|---|---|
| P1 骨架 | `cmd/pandora` 与 cobra；`pkg` 下的 config、log、db、tx、redisx、errs、httpx（reqid、恢复、错误中间件、安全头、超时）、jwtx、crypto（HKDF、Sealer）、ratelimit、pagination；asynq 的 Server 和 Scheduler 外壳；goose 与 `00001_base.sql`；`.golangci.yml` 与 depguard 生成脚本；CI 新增 job：lint、迁移往返、新树单测 | `pandora serve` 起得来，`/healthz` 回 200，日志带 req_id；`pandora worker` 能跑一个示例周期任务；`pandora migrate up/down/up` 在 CI 通过；depguard 能拦住一个故意违规的样例（样例不入库） |
| P2 鉴权与用户 | identity、auth、settings、audit、idempotency 五个模块；refresh 接口；前端令牌改造 | e2e 的登录、注册、找回、改密、跨域令牌、IAM-006、重认证、停用即吊销各段全绿；前端 api 测试覆盖刷新单飞 |
| P3 交易 | catalog、order、payment、ledger、promo、commission、giftcard，以及 subscription 的核心（表、开通、续期、换套餐、加流量、状态口径；结算离不开它）；decimal。分四波：catalog、ledger、promo → subscription 核心、payment → order → commission、giftcard。`plan_node_pools` 推到 P5 与 node 一起建 | 下单、结算、释放、换套餐、佣金、挂账、查单各条 PG 集成测试改写后通过；e2e 回调重放只记一笔账；易支付「990 分 ↔ 9.90」与篡改用例通过；账本配平检查在库里生效 |
| P4 订阅 | 订阅链接渲染与拉取、链接列表与重置、用量、到期与配额滚动任务（订阅的表与开通等核心已在 P3）。可下发的线路经 subscription 定义的 `NodeSource` 接口取，由 node 模块在 P5 实现并装配；P4 用替身测 | 订阅格式 UA 分支全覆盖；渲染结果与旧实现逐字节对比一致（用固定种子数据做 golden）；拉取（正常、过期、吊销、宽限、限流、伪装 404）、重置、到期、配额滚动的 PG 集成测试通过 |
| P5 节点 | node 模块后台编排；proto 与 nodeapi；Enroll 与 Session；pdnd 客户端改造；nodesim 与 acceptancepanel；实现并装配 subscription 的 `NodeSource`（可下发资格、内核字段翻译、线路缓存与纪元） | expiry_e2e 在新二进制上全绿（要真实节点夹具，随 P5 做）；冒烟：200 用户、5 节点、60 秒零 5xx；删人后节点秒级断线（node-e2e 真机）；证书续期、吊销断流、supersede 都有集成测试 |
| P6 其余 | certs（10-14 下线，迁移 00048）、notify、support、content、appearance、plugin、report；看板改为调属主 service | 后台各页面 flow-walk 通过；admin_e2e 全绿 |
| P7 切换与删旧（进行中） | 安装脚本（Redis、单二进制、systemd、nginx）；删除旧代码、旧迁移、旧守卫（行数豁免表、RESERVED-TABLES、routebudget）；更新 README 和 `.claude/rules` | 全新测试机上安装成功；全部 e2e、Playwright、节点验收在新二进制上通过；仓库里不再有 `aegis-*` 命令和 `internal/domain` |
| P8 换栈后 | 用旧成绩单作基线复测，再做性能与占用优化 | 第一轮测试范围见 [perf-test-plan.md](perf-test-plan.md) |

每一步的提交都要求：本机 lint 和单测通过（本机 Go 1.26.9），推送后 CI 全绿。涉及认证、钱、迁移、节点通道的改动，合入前另派一个没参与实现的 opus 子 Agent 做只读审查。

---

## 18. 产品问题与结论（用户 2026-10-12 定）

| # | 问题 | 现状 | 结论 |
|---|---|---|---|
| Q1 | 订阅状态要不要精简为 active、expired 两个，外加「续费窗口已关」标记？ | 定义了 8 个状态，trialing、past_due、grace、paused、cancelled 都没有写入入口 | **精简**。以后真做试用、暂停、取消时再加 |
| Q2 | 退款要不要做？ | 退款表都在，但没有任何写入方，后台和门户也没有退款入口 | **本阶段不做**，相关表和守卫不建；以后做的话按新规矩单独设计 |
| Q3 | 佣金的基数包不包括余额抵扣的部分？ | 包括（基数 = 订单总额，含余额抵扣） | **按订单总额，含余额抵扣**（维持现状） |
| Q4 | 后台会话的寿命和空闲超时？ | 与门户相同，30 天，没有空闲超时 | **后台**：绝对寿命 7 天，空闲 2 小时失效；**门户**维持 30 天 |
| Q5 | 各类数据保留多久？ | 审计永久保留；6 张表从不清理 | **按此执行**：审计 400 天；幂等键 30 天；注册会话和验证码 7 天；插件和通知投递记录 90 天；批量建用户的 job 30 天；流量与指标沿用现有期限（48 小时到 400 天） |
| Q6 | 28 个种了但从不检查的权限码删不删？ | 种子里有，路由不检查 | **删除**；随后 Q8 把权限码整体取消 |
| Q7 | 登录要不要按账号限制失败次数？阈值多少？ | 只按 IP、路由和 /24 网段限流；Redis 故障时放行 | **按此执行**：同一账号 15 分钟内失败 10 次，暂停 15 分钟（期间口令正确也拒绝，提示稍后再试）。已知代价：可能被人拿来锁别人的账号 |
| Q8 | 后台要不要分角色、权限码、临时提权？ | 6 个内置角色、44 个权限码、可临时绑定，缺权限回 404 | **不分**：后台权限只分有和没有，是管理员就能做全部后台操作（第 9 节） |

---

## 19. 换栈时顺带消掉的旧缺陷（不单独修）

| 缺陷 | 在新设计里怎么消失 |
|---|---|
| 没有刷新接口，access 令牌 30 天 | 第 8 节 |
| 登录与改密之间有竞态 | 凭据纪元 `uepoch` |
| SSE 不随吊销断开 | `rt:sess:{sid}` 关流 |
| reauth 不按 audience 校验、不写 last_reauth_at | reauth_at 记在会话里 |
| 设为管理员不踢门户会话 | 授予时吊销 |
| 主密钥直接当 AES 密钥和 HMAC 盐 | HKDF 子密钥 |
| `pay --key` 让密钥出现在 argv 里 | 改从 stdin 读 |
| 节点手工吊销不吊销 UniProxy 令牌，也不断开在途的 SSE | 通道整体替换；吊销即关流 |
| 节点身份 90 天硬过期，不能续期 | 会话内续期 |
| 在线 IP 不按服务用户过滤 | 第 11.3 节 |
| 流量计费用 float64 | 倍率存 NUMERIC(6,2)、Go 里用 decimal，扣量向零截断 |
| agent_version 写死，HeartbeatOutput 被丢弃 | Hello 带真实版本；会话双向 |
| 幂等键因为禁止删除而永远清理不掉 | 去掉禁删触发器，加保留期任务 |
| 6 张表无限增长 | 第 12 节的保留期任务 |
| 支付开通通知只回看 2 小时 | 在开通事务里直接写 delivery |
| 中间件直接写幂等 SQL | 移进 idempotency 模块的 repo |
| 审计被当作业务数据源（改密失败限流、登录失败去重、同源 IP 判断） | 前两项改用 Redis 限流；同源 IP 改为 audit service 带时间窗的查询 |
| 审计哈希链造成全局串行和 40001 | 删除哈希链 |
| CSV 导出里用浮点表示钱 | decimal |
| 门户余额接口写死 "CNY" | 10-16 起全系统只有人民币，接口不再带币种 |
| 证书相关 15 条路由没有登记在 routes.txt | routebudget 随旧代码删除；新路由表由 gin 导出，测试检查 |
