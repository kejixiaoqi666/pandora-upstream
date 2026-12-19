---
globs:
  - "panel/frontend/dev/mock/admin/security*.ts"
  - "panel/frontend/tests/mock-admin-security*.ts"
---

# 假后端：安全

- 安全（`admin/security.ts` 与同前缀的 `security-shared`、`security-audit`、`security-access`、`security-clusters`）照 Go 由审计行现算，不写死结果：
  - 审计行可带 `data`（reason 之外的键，照 Go 各写入方的键名造：余额调整、节点修改、渠道开关、改账号状态、延长订阅几类种子带了），列表回 `data` 时并上 `reason`（Go 的 reason 就是 `data->>'reason'`）
  - 审计行带内部 `ip_hash`（直接用 IP 串；存量行 source_ip 为 null 但 ip_hash 仍在；早于 30 天的种子按存量写）；对象可读名读时由 `labelOf` 解析，只有用户（邮箱）和工单（工单号）
  - 搜索照 Go：动作包含；邮箱反查出的 id 命中操作人或「对象是这个用户」；整串等于对象 id 或操作人 id。操作者类型只有 user / admin / system / anonymous；动作代号只用 Go 写的（对照 `security/audit-actions.ts` 的 `ACTION_NAMES`）
  - 风控聚类 `computeClusters` 和用户画像 `profileOf` 都由审计行算：近 90 天、操作者是用户、按 ip_hash 分组；画像经 `setProfileSource` 交给 users.ts 的 profile 路由；复核结论按 ip_hash 存在 `reviews`
  - 每个用户只从自己的 `homeIp(i)` / `mobileIp(i)` 出现，共用 IP 只来自 `CLUSTER_SCENES`；pending 账号没有登录行，`tick` 只让 active 账号登录成功
  - 场景：k.liu（`userStore[1]`）最后成功登录在两天前，之后是机房 IP 发起、对象是他的匿名 `user.login_failed`（种子和 tick 都按 10 分钟去重）；tomato2（`userStore[25]`）和 tomato、tomato3 共用机房 IP 203.0.113.45，聚类和画像都是高风险
  - 套餐审计：种子（`plan_version.publish` / `plan.usage_update`）由 plans-store 的版本生成；运行中 `plans.ts` 的每个写接口成功时照 catalog 的 `ActionPlan*` / `ActionVersionPublish` 记一条（新建带 `publish: true` 先 `plan.create` 再 `plan_version.publish`，对象 `plan_version`；空操作不记）。别的模块要记后台审计都经 `security-audit.ts` 导出的 `recordAdminAudit(ctx, ev)`（单向 import，security-audit.ts 不 import 调用方）；拉取结果只有迁移 00017 的五种，UA 族照 `render.UAFamily`
  - 溯源总览（`admin/security-trace.ts` 的 `traceRoutes(deps)`，security.ts 把 `audit`、`fetches`、`geoOf`、`uaFamily`、`userStore` 与写 `security.source_ip_viewed` 的回调传进去）每次读时由审计行与拉取日志现算，口径照 identity `trace.go` / `trace_merge.go` 与两路 `trace_reads.go` 的 SQL：审计一路只算带 ip_hash、操作者 user / anonymous 的行，按明文 IP 合并两路（存量行无明文、不进合并）；账号排行的候选照 `traceAccountSortPair`。与 Go 不同处：数据量小，两路不截头部（Go 每路 5000 个 IP / 100 个用户，超了 `distinct_ips_approx`），所以 `distinct_ips_approx` 恒为 false；地区取归属地前两段模拟 Country + Region；「显示」令牌是 `mock-` + base64url(`秒|管理员 id|IP`)，不加密，只校验签发人与 2 小时有效期。守卫 `tests/mock-admin-security-trace.test.ts`
  - 读访问日志、聚类列表、用户画像都不记 `security.source_ip_viewed`（照 Go，用户 10-21 定），只有溯源「显示」记
  - 用户画像照 Go 的 `userProfileResponse` 仍带 `events`（本人作为操作者的审计），后台页面不读它；要删得先删 Go 的字段，假后端跟着删
  - 守卫：`tests/mock-admin-security.test.ts`、`tests/mock-admin-security-profile.test.ts`
- 发布开关的账号名单（`admin/security.ts` 的 `switchAccounts` 与 `ACCOUNT_SCOPED`）照 settings `switch_accounts.go`：只有四个收名单的发布开关能改，别的码 409；邮箱不区分大小写在 `userStore` 里找，不存在、不是 active 的回 422 `fields.email`，上限 50；已在 / 不在名单里不记审计；邮箱与 active 读时现查用户表。种子：独立节点的名单里一个正常账号、一个已停用的。守卫 `tests/mock-admin-security.test.ts`
