---
globs:
  - "panel/internal/module/identity/**"
  - "panel/internal/module/auth/**"
---

# 身份（identity）与登录会话（auth）

这份只放分工与账号枚举防护（两个模块的各个入口共用）。其余按子领域拆在下面几份，改到对应代码时自动加载；要用到某一节而它没加载时，直接打开那份。

| 文件 | 管什么（原来这份里的哪几节） |
| --- | --- |
| `module-identity-credentials.md` | 口令与 Argon2id（含改密、两步验证）、会话（Redis） |
| `module-identity-admin.md` | 管理员与用户管理、注册与登录设置（signup 组）、邀请 |
| `module-identity-account.md` | 后台改用户与注销（改邮箱、注销、彻底删除、批量封禁、搜索框） |
| `module-identity-trace.md` | 溯源总览、后台安全读路径 |

## 分工
- identity 管用户、口令、注册、找回密码、改密、邀请码、用户组与后台用户管理；auth 管登录、refresh、登出、快捷登录、管理员名单。会话状态全在 Redis（`panel/internal/module/auth/service/store.go`），PG 里 auth 只有管理员名单与 AI 运维令牌（`admin_api_tokens`）。
- 两边互相要的能力走 `panel/internal/module/identity/service/ports.go` 的接口：`SessionRevoker`、`AdminGuard`、`StaffGuard` 由 auth 实现，`VerificationMailer` 由 notify 实现，启动时 `Use*` 注入。改这些接口要同时改实现方。
- 注册试用、注销与解绑走 `ports_xb.go`：`TrialGranter`、`AccountCloser` 由 subscription 实现，`OrderCanceller` 由 order 实现，`CommissionVoider`（注销时锁佣金、作废未打款的佣金与申请中的提现，有已批准未打款的提现时拒绝）由 commission 实现，`TelegramUnbinder` 由 notify 实现；没注入时调用处回 Internal，`MissingPorts` 会列出来（wire.go 启动时检查）。
- 后台权限只分有和没有：在管理员名单里且账号 active 就能做全部后台操作，没有角色和权限码（用户 2026-10-12 定）。

## 账号枚举防护
- 注册、登录、找回密码、邮件链接登录四个入口，账号存不存在对外的状态码、正文和耗时都一样（11-30 定，不改成如实回「该邮箱未注册」「密码错误」「该邮箱已注册」）：
  - 登录（`Authenticate`）的每条失败路径都各付一次 Argon2id 和一次 bcrypt：不存在、没有口令、Argon2id 口令错再比一次固定 cost 10 的哑 bcrypt（`dummyBcrypt`）；迁入账号 bcrypt 口令错再跑一次 `dummyVerify`。少一份，迁入账号（bcrypt 失败约 71ms）与不存在的邮箱（约 32ms）就能按耗时分开。守卫 `legacy_password_pg_test.go` 的 `TestAuthenticateFailurePathsPayBothHashes`（经包级变量 `argonDerive` / `bcryptCompare` 按调用次数断言，不写耗时断言）。
  - 找回密码、邮件链接第 1 步对不存在、非 active、管理员的邮箱回同样的 200，但不写码不发信。
  - 注册第 1 步对已注册的邮箱照常给令牌、不发码；第 2 步撞上已有账号（含并发撞唯一约束）回 `ErrRegistrationExpired`「注册已过期」，不回「邮箱已注册」。
- 口令错、用户不存在、登后台的不是管理员、管理账号登用户端，auth 一律回同一个 401 `errInvalidCredentials`「邮箱或密码不正确」，都计失败次数；管理账号登用户端另在审计里记 `staff_portal_blocked`（审计值不改，用户 11-30 定）。
- 停用 / 封禁账号**口令对时**回 403 `errAccountDisabled`「账号已停用」（用户 10-21 定）：用户端一律这样回；后台只对管理员名单里的人这样回，其余同口令错。前提是 identity 只在 `verifyPHC` 通过之后才回 `ErrAccountInactive`，不许把状态判断提前（否则不知道口令的人也能探出停用状态）；口令对也计一次登录失败（第 11 次 429），不建会话。快捷登录第 2 步遇停用账号同样回它；邮件链接第 2 步先比凭据纪元、停用会推进纪元，所以停用前签发的链接通常回「登录链接无效或已过期」，只有状态已改、纪元还没推进的竞态才回「账号已停用」。已知代价：拿到停用管理员正确口令的人，在后台入口从 403 / 401 能看出它是不是管理员（账号活跃时正确口令本来就看得出，增量很小），不当成泄漏处理。守卫：auth 的 `TestLoginDisabledPublic`、`TestLoginDisabledCountsAsFailure`、`TestLoginDisabledAdminAudience`、`TestQuickLoginDisabledAccount`，identity `flows_pg_test.go` 断言停用账号口令错仍是 `ErrInvalidCredentials`。
- 找回密码第 2 步一切「对不上」（没有码、过期、次数用完、账号不可用）统一回 `errCodeInvalid`。
