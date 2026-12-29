---
globs:
  - "panel/internal/module/identity/service/admin.go"
  - "panel/internal/module/identity/service/groups.go"
  - "panel/internal/module/identity/repo/groups.go"
  - "panel/internal/module/identity/service/ops_generate*.go"
  - "panel/internal/module/identity/service/ops_bulk.go"
  - "panel/internal/module/identity/handler/ops_bulk.go"
  - "panel/internal/module/identity/service/captcha.go"
  - "panel/internal/module/identity/service/signup_policy.go"
  - "panel/internal/module/identity/service/registration.go"
  - "panel/internal/module/identity/repo/registration.go"
  - "panel/internal/module/identity/service/invite*.go"
  - "panel/internal/module/identity/repo/invites.go"
  - "panel/internal/module/identity/handler/invite_xb.go"
  - "panel/internal/module/identity/service/referrals.go"
  - "panel/internal/module/identity/service/referrer.go"
  - "panel/internal/module/identity/repo/referral_changes.go"
  - "panel/internal/module/identity/model/referral_change.go"
---

# 身份与登录会话：管理员、注册设置与邀请

`module-identity.md` 的子领域（分工、账号枚举防护与索引在那份）。

## 管理员与用户管理
- 停用、封禁用户前在同一事务里过 `AdminGuard`：是最后一个有效管理员就 409。批量停用同源账号跳过管理员（`DisableIPClusterAccounts`）。
- 管理员不能走用户端自助找回密码，只能用 `pandora admin reset-password`。
- 删用户组先锁组、数组内用户（有就 409），再按引用统计拦权限组名单、套餐可见名单、优惠券（409，`ensureGroupUnused`），再删（`DeleteGroup`）。用户组专属价已删（10-16 定），组的引用统计只剩套餐可见、优惠券、权限组。组的 code 建后不可改。
- 用户组停用（10-14 定，`user_groups.status` active / disabled，`SetGroupStatus`，`POST /v1/user-groups/:id/status`，幂等、写审计 `user_group.status_changed`，可再启用）：只挡新成员——`AssignGroup` 对不在该组的用户回 409（本来就在组里再提交同组不拦），批量生成入队回 422 `fields.group_id`「分组已停用」、执行时复查（`errGenerationGroupDisabled`，任务失败）；读组状态用 `repo.GroupStatus`（FOR SHARE，与停用、删组互斥）。已有成员完全不受影响：用户端、订阅拉取、节点名单、订阅域名都不看 status。后台各处的分配下拉隐藏停用组（前端，见 screens-admin-users）。
- 后台新建单个用户 `AdminCreateUser`（`POST /v1/users`，幂等 `user_admin_create`）与命令行建号 `CreateUser` 共用 `createUser`：邮箱照常校验与拒占位域名，口令后台按普通用户、命令行按后台人员规则；用户组在事务里 `GroupStatus` 复查（不存在、已停用 422 `fields.group_id`），邮箱撞号 409；邮箱直接算已验证，不开套餐、不发邮件、不发插件事件（与批量生成同口径），审计 `user.created`（`via` 为 admin 或 cli，带组与原因）。响应只回 id 与邮箱，不回口令。
- 批量生成账号是 asynq 任务 `identity:generate_users`：请求只登记任务、写审计、提交后入队；任务 ID 带认领代数 `attempts`，`reconcile:user_generation` 每分钟补排卡住的任务并清过期结果。结果含明文初始口令，只存密文（`generationResultAAD`），只有提交人能下载、每次下载记审计，24 小时后清密文。
- 用户导出、按条件预览、群发收件人共用同一套 `BulkFilter`；导出审计写不进去就整单失败，不交出名单（`ExportUsers`）。CSV 单元格过 `CSVCell`。

## 注册与登录设置（settings 的 signup 组）
- 人机验证（reCAPTCHA v2 / v3、Turnstile）在注册第 1 步、找回密码第 1 步、邮件链接登录第 1 步校验（`captcha.go`），没开时不查；第三方校验接口连不上回 422 `fields.captcha`，不放行。服务商回的 `hostname` 必须是 settings `SiteURLAliases` 里某个地址的主机名（当前主域名、改之前的那个、配置的 `public_base_url`：改域名期间旧域名上打开的页面也是本站；一个都取不到时按不可用处理）；v3 的 `action` 必须与入口一致（`register`、`password_reset`、`mail_login`，前端 `getToken` 传同一个值）。注册第 1 步先做 IP 限额再调第三方（少打一次出站请求；代价是共用出口 IP 时不过人机验证的脚本也能耗光这个 IP 的注册额度，影响只限这个 IP）；找回与邮件链接第 1 步先过人机验证，再按邮箱限频（按邮箱的额度不能让没过人机验证的请求占用，否则换 IP 就能锁住别人的找回）。只看设置的拒绝排在这些之前：注册关闭、要验证邮箱而邮件暂停（注册第 1 步），没配 SMTP、邮件暂停（找回第 1 步）都在 IP 限额与人机验证之前直接回，不占额度、不打第三方（site-config 本就公开这些状态）。secret 只经 Sealer 封存，后台只回 `has_captcha_secret`。用户端入口页 CSP 的放行来源在 `panel/internal/app/customer_csp.go`。
- 邮箱规则在 `signup_policy.go`：后缀白名单开时域名必须在名单里；Gmail 别名限制只管 gmail.com / googlemail.com 的 `.` 与 `+`。注册第 1 步按 IP 限额（缺省开、10 次 / 1 分钟、可关），路由上的 `reg_start` 只留全局维度。
- 注册试用在 `CompleteRegistration` 的同一事务里调 `TrialGranter`，每人终身一次（`subscription_trials` 主键）；套餐不可用时 subscription 记日志跳过，不挡注册。
- `signup.invite_never_expire` 关时个人邀请码用一次就失效（`ConsumeInvite(id, singleUse)`）；后台发的码不受影响。

## 邀请
- 一人可同时持有多个 active 个人码，上限 `signup.invite_max_codes`（缺省 5）；`MyInvite` 懒生成第一个码前先锁用户行，`CreateInviteCode` 在锁内数 active 再插。
- 邀请访问量 `RecordInviteVisit`：同一 IP 对同一码 24 小时只计一次，Redis 键是 IP 与码的 HMAC，不存 IP 原文；任何失败都静默返回（访问量只是参考），路由限流不加 StrictMode。
- referrals 只追加：后台改邀请人写 `referral_changes`（只追加），「当前邀请人」一律读视图 `effective_referrals`（`Referrer`、`ReferralCount`、`Invitees` 都读它）。改邀请人先锁全局邀请图（`LockReferralGraph`），沿视图往上查 100 层防环，不能设成自己或自己的下线；只影响以后订单的计佣。
