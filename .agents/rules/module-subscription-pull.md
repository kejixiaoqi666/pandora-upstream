---
globs:
  - "panel/internal/module/subscription/service/pull*.go"
  - "panel/internal/module/subscription/handler/subscribe*.go"
  - "panel/internal/module/subscription/handler/public.go"
  - "panel/internal/module/subscription/handler/legacy.go"
  - "panel/internal/module/subscription/handler/import_*.go"
  - "panel/internal/module/subscription/service/import_*.go"
  - "panel/internal/module/subscription/service/user_caps*.go"
  - "panel/internal/module/subscription/service/fetchlog*.go"
  - "panel/internal/module/subscription/service/inactivity*.go"
  - "panel/internal/module/subscription/repo/inactivity*.go"
  - "panel/internal/module/subscription/handler/inactivity*.go"
  - "panel/internal/module/subscription/service/fetch_rows*.go"
  - "panel/internal/module/subscription/service/trace_*.go"
  - "panel/internal/module/subscription/service/rule_groups*.go"
  - "panel/internal/module/subscription/service/decoy*.go"
  - "panel/internal/module/subscription/service/blocked_token*.go"
  - "panel/internal/module/subscription/service/watermark*.go"
  - "panel/internal/module/subscription/service/covers*.go"
  - "panel/internal/module/subscription/service/insider_group*.go"
  - "panel/internal/module/subscription/service/watch_*.go"
  - "panel/internal/module/subscription/repo/fetch*.go"
  - "panel/internal/module/subscription/repo/trace*.go"
  - "panel/internal/module/subscription/repo/user_caps*.go"
  - "panel/internal/module/subscription/repo/logs*.go"
  - "panel/internal/module/subscription/repo/watch_reads*.go"
---

# 订阅模块：订阅拉取

订阅域名分组在 `module-subscription-domains.md`。

## 订阅拉取（`GET /:prefix/:token`）
- 认证不缓存；前缀进程内 `atomic.Pointer` 缓存，不对就不查库（`service/pull.go`）
- 除「令牌有效、可救回」外一律 `ErrPullDenied` → handler 伪装 404；过期回 200 + `render.RenderExpired`（`service/pull.go`、`handler/subscribe.go`）
- 凭据可用：`active`，或已吊销但 `grace_until` 仍晚于 now；换链接 `rotateLocked` 吊销时 `grace` 传 nil、立即失效（`service/pull.go`、`service/rotate.go`）
- 令牌按 `token_hash` 查库后再 `hmac.Equal`；短于 16 字符不查库（`service/pull.go`）
- 客户端加的扩展名（`.yaml` `.yml` `.json` `.txt` `.conf`）只经 `TrimTokenExt` 去掉（`service/pull.go`）：认证、分销链接解析、交给防御中心的令牌（handler 的 `guardCheck` 与 `noteDenied`）都先过它。防御中心按令牌哈希记黑名单、每令牌日额度与多 IP 泄露检测，两边口径不一致时加个扩展名就能绕过
- 旧版（Xboard）订阅地址 `GET /api/v1/client/subscribe?token=`（`handler/legacy.go`）：补上配置的路径前缀后走与 `/:prefix/:token` 同一条拉取。由发布开关 `release.subscription.legacy_link` 控制，迁移 00186 按库里有没有 Xboard 迁入数据种（`legacy_orders`、`user_legacy_passwords`、`commission_openings` 任一有行就开，否则关；期初佣金只追加不清，前两张被清空的迁入库靠它不误判成关；一次性跨模块读，只在迁移当下读），之后在后台「安全 → 开关」改；升级之后才导入 Xboard 数据的站点要手动打开。这条路径**不注册成路由**，挂在公开引擎的 NoRoute 链上（`LegacyNoRoute`，`app/serve.go` 装配）：只有「路径对、GET、开关开着」才进拉取，其余交给原来的探测统计 + 404，关着时任何方法（含 PROPFIND 之类非标准方法）与没注册的路径逐字节相同（守卫 `app/legacy_link_pg_test.go`）。注册成路由会让 `HandleMethodNotAllowed` 回 405 或带出 Allow 头，别改回去。读开关出错按关闭处理、记 ERROR；缺行按开处理（settings 的 `SwitchEnabled` 口径）
- 凭据每小时拉取上限是 settings 的 `subscription.fetch_limit_per_hour`（缺省 60、1–10000），拉取经 `SubscriptionDelivery` 每次现读，改了立即生效；后台在订阅附加设置卡改（`GET/POST v1/settings/subscription` 的 `fetch_limit_per_hour`，部分更新）。
- 每个用户手里还算一份的订阅数 `HeldCountsByUser`（`service/user_caps.go`、`repo/user_caps.go`，一条 SQL：`renewal_closed_at IS NULL`，即 `StateLive` 加 `StateRevivable`；能续回的也算一份是用户 10-20 的产品决定）给 order 查每人订阅数上限用。别和按套餐计数的 `LiveSubscriptionCounts`（`service/report_reads.go`，catalog 用）混了。
- 成功/过期提示才占凭据每小时限流；未认证失败按来源 IP HMAC 采样落库（`service/pull.go`、`service/fetchlog.go`）
- 给 identity 溯源总览的读（`service/trace_reads.go`，实现 identity 的 `TraceFetches` 端口）：`TraceFetchIPs` 按来源 IP、`TraceFetchUsers` 按用户聚合拉取日志，各一条 SQL，走 `subscription_fetch_log_time_idx (fetched_at)`，都先在原表窄聚合（按 IP 的是 (ip_hash, ua_hash, user_id)，按用户的先按 (credential_id, ip_hash, ua_hash, ua_family) 不连表分组、再连凭据并到用户），后面的 CTE 从窄聚合派生，不物化整窗原始行；`TraceFetchUsers` 只补查（Limit = 0）时先取这些用户的凭据、走 `subscription_fetch_log_cred_idx`，共用 IP 再按这些 ip_hash 过滤同窗口别人的拉取，这一步的 CTE `other` 必须 `MATERIALIZED`（只引用一次会被内联进 EXISTS，拉取表没有 ip_hash 索引，每个 IP 全表扫，30 天实测 24 分钟）；按明文补查的 IP 在这里规范写法后用 `InfoHMACSubAudit` 算哈希（与审计盐不同，两路只按明文合并）；排序列只从 repo 白名单取。30 天窗口约等于整张表（保留 31 天）的扫描。性能测试机（PG 按生产 drop-in 限 512MB、work_mem 4MB）实测 400 万拉取行、30 天窗口中位数：按 IP 10.3 秒、按用户 6–6.4 秒、只补查 3.4 秒；7 天都在 1.2 秒内、24 小时 0.25 秒内（`ops-local/netcup-perf/trace-explain-20261020/`）。按 Profile-Update-Interval 12 小时，1 万用户约 150 万行；`pandora_app` 语句超时 15 秒，到这个量级前改按日汇总表，不加 ip_hash 索引（拉取是最热的写路径）
- `Profile-Update-Interval`：正常 12 小时，过期 1 小时；续费页 `renewalPageURL`（`service/pull.go`）
- 查询参数：`target`/`flag`/`type` 选格式（`subscribeTarget`）；`types` 按协议过滤、`filter` 按名字关键字过滤（`render.ParseTypes`/`ParseKeywords`，口径照 Xboard）（`handler/subscribe.go`）
- 订阅分流组（settings 的 `subscription.rule_groups`，用户 11-30 定）：拉取快照里与附加设置一起读（`ExtrasSettings.SubscriptionRuleGroups`），经 `service/rule_groups.go` 的 `renderRuleGroups` 只留开着的组交给 `render.Request.RuleGroups`；蜜罐假订阅（`service/decoy.go`）取同一份快照里的组，和真订阅同形；四条假节点照名字填落地国家（HK、JP、SG、US），排除香港的组不收香港那条（守卫 `decoy_test.go`）；保存走同一个 `SubscriptionExtrasListener` 提交后失效。缺行是两组预置关着（新装）；迁移 00190 在不是新装的库（`users` 或 `subscriptions` 有行，12-01 定：升级前每个站的订阅都写死带这两组，不只 Xboard 迁入站）上种两组开着、内容同缺省（守卫 `db/migrations/rule_groups_test.go`）。渲染口径见 `subscription-render.md`「分流组」
- 订阅附加设置（信息节点、协议前缀，settings 的 `subscription.info_nodes` 等）与订阅域名分组（本模块的表）在拉取侧走进程内快照，30 秒过期（`service/pull_extras.go`）；附加设置由 settings 在提交后经 `SubscriptionExtrasListener` 回调 `SubscriptionExtrasChanged`（`pullExtras.invalidate`：代号加一并清空，失效前开始的重读读完也不写回），本进程保存订阅域名后同样调 `invalidate()`；快照里记着读库前的代号，读时与当前代号比对（`fresh`），所以即使在「比完代号、写回之前」失效、旧内容被写了回去，也会作废重读。30 秒只是兜底。重读失败时有旧快照就沿用、打 Warn、5 秒后再试，没有旧快照才让拉取失败
- 分销订阅的自定义线路（reseller 的 `ResellerBrands.Brand`，与品牌名一次读出，`profileOf`）经 `liveInput.CustomLines` 接在信息节点后面进 `render.Request.InfoLines`：同样只进手选组、只在有真实线路时插，不受 `subscription.info_nodes` 开关管，所以 ETag 那遍关掉信息节点的渲染里仍有它，改了线路 ETag 跟着变（守卫 `TestResellerCustomLinesInPull`）；过期、暂停提示不带。零售订阅没有
- 信息节点的「距下次重置」用 `PullByTokenHash` 里同一行配额顺带取的 `traffic_period_end`（`PullRow.TrafficPeriodEnd`），不另查库；`Subscription-Userinfo` 的总量 = 这一行的上限 + 送的量（`bonus_value`，不限量的行按 0）

- 没有后台订阅模板接口与流量重置记录接口（用户 10-21 同意删掉），订阅一律用内置模板。重置日志 `traffic_reset_logs` 照写，`ResetsUsed` 照读；它只剩 `traffic_reset_logs_sub_idx` 一个索引（`PaidResetCounts` 用），以后加按别的列读的 SQL 要连索引一起加
- 导入页（浏览器打开订阅链接，`wantsImportPage`）：页面是前端 `src/customer/import/`（React + kit，`vite --mode import` 构建成一个自带脚本、样式与图标的 `import.html`，接在用户端构建之后写进 `dist/customer/`，随用户端产物嵌入，webapp 不直接下发它）。订阅域名上 nginx 只放行拉取路径，所以页面不能引任何文件。`serve.go` 启动时读它交给 `Handler.UseImportPage`（`checkImportShell` 核占位与不引外部文件）；没构建的二进制里没有，浏览器打开链接就按普通拉取回配置。handler 只换占位：`__NONCE__` 换成每次请求的随机 nonce、`__IMPORT_DATA__` 换成 `importPageData` 的 JSON（键名与前端 `customer/import/logic.ts` 的 `ImportData` 一致），CSP 走响应头（`importPageCSP`：只放行带 nonce 的内联脚本与样式、data: 图片、同源 beacon，`frame-ancestors 'none'`）。各设备 App 名单直接用用户端 `customer/screens/common/clients.ts` 的 `CLIENTS`；每个 App 的图标代号、深链、官方下载地址都在 `customer/screens/common/apps.ts` 的 `APPS`（一张表，图标文件在 `customer/import/icons/<代号>.webp`；下载只收 App Store、官网和官方 GitHub 发布页的文件，带版本号的写死，升级见 deps-upgrade skill 第 7 节）。「下载」的地址和用户端同一个取法（`apps.ts` 的 `appDownload`）：后台「客户端下载」填了用后台的，没填用官方地址；后台填的只在 `wantsImportPage` 这条路上读（`SiteSettings.PublicDownloads`，普通拉取不多查），随 `importPageData.downloads` 下发，handler 只留 https、有主机名、不带账号口令的地址，零售与分销导入页都有。加 App：`APPS` 一条加图标文件，进哪台设备的推荐改 `CLIENTS`，能一键添加的再加 Go `service.ImportApps` 与后台 `import-stats-model.ts` 的显示名，「点一次更新」补 `app-update.ts`；守卫 `apps.test.ts`（图标、下载、统计代号对 Go）、后台 `import-stats-model.test.ts`、`common.test.ts`。手机上点「导入」2 秒后页面还在前台才提示怎么办（先点「下载」，或手动添加），电脑不判（浏览器先弹确认框，页面不进后台）。「去续费」：零售是 `renew_url`（已到期才有，去站点续费页）；分销是 `shop_renew_url`（分销商自己填的店铺页，`ResellerImportBrand.RenewURL`），套餐是一次性、关了续费或已删除时不给，免得客户白付一笔；分销的 `renew_url` 恒为空，不露站点（守卫 `reseller_leak_pg_test.go`）。用量与进度条写剩余、和我的套餐同向；均速线的位置是 `time_left`（`periodLeft`，本期时间还剩的占比，和用量同一行配额），一次性、不限量、待激活、已到期为 0 不画。`days_left` 不满一天算一天，永久、待激活、已到期为 0。守卫：`handler/import_page_test.go`、`web/app_test.go` 的 `checkSinglePage`、前端 `customer/import/logic.test.ts`、`customer/screens/common/apps.test.ts` 与 `tests/ui/runtime.spec.ts` 的导入页一条

## 订阅导入限时（防泄露，`service/import_window.go`）
- 设置：settings 的 `subscription.import_guard`（`off` 缺省 / `first` 导入一次后关 / `window` 限时）与 `subscription.import_guard_minutes`（1–60，缺省 5），在订阅附加设置卡改，经 `SubscriptionDelivery` 每次现读，关掉立即生效
- 窗口存在 `subscription_credentials.import_open_until`（迁移 00221）。只关「导入」：链接不换、`proxy_uuid` 不动，已导入客户端里的节点照常能连，只是不能再更新订阅
- 拉取闸门 `importGuarded`（`service/pull.go`）只拦：开关开着、非分销订阅、非运维拉取、没带 `X-Pandora-Core-Types`（自家客户端）、判定是能拉（live / grantOnly）的那次；窗口关着记 `import_closed`（按（结果, 凭据, 来源）采样，同 revoked）后回 `ErrImportClosed`（对外同 `ErrPullDenied` 伪装 404，但 handler 不调 `noteDenied`：令牌是对的，App 窗外自动更新不能算猜令牌、触发自动封禁）。浏览器导入页（`ImportPage`）同样判窗口、不消耗 first 模式的那一次，分销导入页照旧豁免。过期提示、私有 DoH 不经这一关
- `first` 模式在过了每小时限流之后 `ConsumeImport` 原子清空窗口，抢不到的那次同样拒；`window` 模式窗口内可拉多次
- 开窗入口：用户端 `POST v1/me/subscriptions/:id/import-open`（`MyOpenImport`，每账号每小时 30 次，审计 `subscription.import_opened`）与后台查看订阅地址 `AdminReveal`（回 `import_open_until`）；`OpenImport` 用 GREATEST，重复点不会把窗口缩短
- 自家客户端靠请求头豁免，头可伪造：这是取舍（防的是链接被转手后在第三方客户端长期用），不是鉴权
- 守卫：`service/import_window_pg_test.go`

## 不活跃暂停（订阅链接暂停，用户 12-08 定）
- 暂停的是拉取，不是时间：`subscriptions.paused_at/paused_by`（迁移 00222）非空时 `PullByTokenHash` 判 `pullPaused`，走过期提示同一形状（`res.Expired = true`，不给续费页），记 `FetchPaused`；到期日照走，节点名单不动；导入页 `paused` 字段单独提示
- 来源 `paused_by`：`system` 长期未用（用户在用户端 `POST v1/me/subscriptions/:id/resume` 自己恢复）/ `reseller` 分销商（分销商或后台恢复）/ `admin` 后台（只有后台恢复）；分销商能恢复 system 与 reseller 的
- 判定（`service/inactivity.go` `RunInactivityPause`，worker 每小时）：settings `subscription.inactivity_pause`（缺省关；天数 7–90、门槛 1–102400 MB）开着时，满一个窗口（从开通、续费、延期、换套餐或恢复起算，`coalesce(inactivity_from, created_at)`）节点流量低于门槛的先发预告（`subscription.inactive_warning`）、3 天后仍不足才停（`subscription.inactive_paused`）；拉订阅本身不算使用
- 预告后又用起来（或改成豁免）：`ClearInactivityWarned` 清预告并把判定起点重置为当下。起点的 Unix 秒就是通知去重键里的轮次（`inactive-warn:<订阅>:<轮次>`），不换的话同一轮再次不用时第二次预告被去重吞掉、标记照记、3 天后照停（守卫 `TestInactivityRewarnAfterReusePG`）
- 不判：管理员的订阅、`inactivity_exempt` 豁免（只有后台 `PUT v1/subscriptions/:id/inactivity-exempt` 能改）、已暂停、已停用
- 续费、延期、换套餐 `restartInactivity`：解除 system 暂停并重新计时；手动暂停不因续费解除。同一口径接在后台换套餐 `AdminChangePlan`、后台把到期延后的 `AdminSetPeriodEnd`（提前不算延期，不动）、分销首次激活 `activateOnFirstUse` 上（守卫 `TestInactivityRestartOnAdminAndResellerPG`）
- 后台：`GET/PUT v1/subscription-inactivity`、`POST …/preview`（开启前看会停多少份）、`GET …/paused`（按来源筛）、`POST …/resume {ids}` 批量恢复、`POST v1/subscriptions/:id/pause`；分销 `POST v1/me/reseller/subscriptions/:id/pause|resume`，列表 `state=paused` 筛
