---
globs:
  - "panel/internal/module/identity/service/password.go"
  - "panel/internal/module/identity/service/account.go"
  - "panel/internal/module/identity/service/reset.go"
  - "panel/internal/module/identity/service/two_factor.go"
  - "panel/internal/module/identity/handler/two_factor.go"
  - "panel/internal/module/identity/repo/passwords.go"
  - "panel/internal/module/identity/repo/two_factor.go"
  - "panel/internal/module/identity/service/legacy_password.go"
  - "panel/internal/module/identity/repo/legacy_password.go"
  - "panel/internal/module/auth/**"
  - "panel/frontend/src/core/password.ts"
---

# 身份与登录会话：口令、两步验证与会话

`module-identity.md` 的子领域（分工、账号枚举防护与索引在那份）。

## 口令与 Argon2id
- Argon2id 走 `passwordHasher` 的两道并发闸（public、admin 各一），排不上回 503；一律在事务外算好再开事务（`panel/internal/module/identity/service/password.go`）。参数内嵌在 PHC 串里，调强后随登录静默重算。
- 口令策略只有长度与「同时含字母和数字」，不加大写、符号组合规则。管理员（`StaffGuard.IsStaff`）至少 12 位：看账号不看入口，从用户端改密也一样（`validatePassword`）。
- 前端的口令预检只有 `panel/frontend/src/core/password.ts` 一份（注册、找回、用户端改密、后台设密码、管理员改自己的密码与假后端都用它），与 `validatePassword` 对同一张用例表 `panel/frontend/src/core/password-cases.json` 跑测试（Go 的 `TestValidatePasswordMatchesFrontendCases`、前端 `core/password.test.ts`）；改规则两边与表一起改。
- 改密：15 分钟错 5 次后一律 429；成功后用户端保留当前会话、吊销其余，后台连当前会话一起吊销（`ChangePassword`）。
- 开启两步验证（`EnableTwoFactor`）在同一事务里吊销本人其余会话、保留当前会话（11-30 定，与用户端改密同口径）：开启前被人拿到的会话不能长期绕开第二步。守卫 `two_factor_pg_test.go` 的 `TestPGTwoFactorEnableAndVerify`。
- 重新生成恢复码 `POST /v1/me/two-factor/recovery-codes`（`{password, code}`，两端都有，进后台只读放行表）：口令与改密共用失败计数，`code` 收一次动态码或一个剩余的恢复码，在事务里核对后经 `repo.ReplaceRecoveryCodes` 整批换成 10 个新码（开启时也用它），回新码明文。**不吊销任何会话**：能答出口令和第二因素的就是本人，旧码随整批替换作废即可。审计 `user.two_factor_recovery_regenerated`（`left_before`、`recovery_codes` 条数，不带码）。剩余个数照旧由 `GET /me/two-factor` 的 `recovery_codes` 给，前端剩不到 3 个标黄。守卫 `TestPGTwoFactorRegenerate*`。
- 登出其他设备 `POST /v1/me/sessions/revoke-others`（只在用户端）：与改密、授予管理员同走 `revokeSessions(uid, 当前 sid, 只吊销用户端)`：事务里删掉本人其余的用户端会话并推进凭据纪元，提交后再补扫一遍，回 `{revoked: n}`（事务里那一遍的条数）；被吊销会话签发的快捷登录令牌随纪元一起失效。管理员会话不动（它们在下次刷新时读到新纪元照常续）。审计 `session.revoked_others_by_user`（资源 `user`，`data.revoked`）。守卫 auth `TestRevokeOtherSessions`。
- 两步验证登录的待验证凭证（auth `store_two_factor.go`）：`tf:` 凭证 5 分钟，`tfa:` 次数用 `ratelimit.Counter`，一张凭证 5 次；作废凭证只删 `tf:`，`tfa:` 按 TTL 自然过期。不要在作废时连 `tfa:` 一起删：已读过凭证的并发请求会在新键上从 1 重数、越过 5 次。守卫 auth `TestSecondFactorAttemptsHoldUnderConcurrency`。

## 会话（Redis）
- refresh cookie 是 `<sid>.<代数>.<随机串>`，第 g 代的随机串 = `refreshSecret`：`HMAC(InfoHMACRefresh, sid ‖ 0 ‖ rt_seed ‖ 0 ‖ g)`，`rt_seed` 是会话建立时的随机种子（存 Redis），登录是第 0 代；Redis 存种子明文与当前、上一代的哈希。不要去掉种子：sid 不保密（审计、会话列表），没有种子时只泄漏主密钥就能算出任意会话的第 0 代。读出会话后先 `refreshAuthentic` 核真伪：假值只回 401、不吊销。Logout 凭本会话任一代真值都吊销。轮换用 Lua 原子 CAS 换成第 g+1 代；`refreshGrace` 内拿上一代来不改状态，发 access 并把当前那一枚原样再发一遍（轮换响应丢了、前端超时放弃的旧请求晚到，都不会把别人手里那枚换掉）；超出宽限再用上一代、或拿出更早的任一代（被人连换了几次），都是重放，整条会话吊销并写 `session.refresh_reuse` 审计（`refreshReused`）。不要改成「宽限内发一枚新的随机值」或「对不上的真值只回 401」：前者让偷到上一枚的人把合法用户那枚挤出记录，后者让偷到当前那枚的人连换两次就把合法用户静默踢掉。守卫：`session_test.go` 的 `TestRefreshLostResponseRecovers`、`TestRefreshGraceThenRotateStillDetectsReuse`、`TestRefreshLateGraceDoesNotDisturbCurrent`、`TestRefreshDoubleRotateDetectsReuse`、`TestRefreshRandomSecretDoesNotRevoke`，`session_refresh_test.go` 的 `TestRefreshSeedBindsValue`、`TestRefreshOtherSessionValueDoesNotRevoke`、`TestLogoutWithOlderGenerationRevokes`、`TestRefreshEmptySeedNeverAuthentic`。
- 开发构建专用的一键登录 `service/dev_login.go`、`handler/dev_login.go`（`//go:build dev`，正式构建里没有）：`DevLogin` 不验口令，但会话与口令登录走同一套（查到账号后先读凭据纪元，再按 id 重读状态与身份——顺序反了，插在中间的停用加吊销拦不住；`newSession`、`issueAccess`、事务里写审计 `auth.dev_login` 再建 Redis 会话，`amr` 记 `dev_login`；成功后与口令登录一样 `TouchLastLogin`，用户端再 `NoteLogin`），分端与口令登录同口径：后台只给管理员、用户端不给管理员、非 active 不给（都回 409，开发时好查）。handler 写 refresh cookie 后回一页小 HTML（写 `pandora-<app>-session` 标志再跳转，`to` 只收站内路径：先整串拒空白、控制字符与反斜杠，再按 URL 解析要求没有 scheme 与 host、以单个 / 开头；浏览器会删掉制表符换行，`/\t/x` 就是 `//x`），forbidigo 按文件放行（`tools/depguardgen` 模板）。守卫：两个目录的 `dev_login_test.go`（`-tags dev`：分端、真会话、纪元竞态、最后登录时间、站外跳转）。
- 每个用户有凭据纪元（`uepoch:`）：登录在验口令之前读纪元，建会话时纪元变了（期间改密、被停用）就不建。吊销用户会话一律经 `SessionRevoker.RevokeUser`：事务里先删 Redis 会话，Redis 失败回 `errs.Unavailable` 让业务事务回滚，提交后再扫一遍并推进纪元。
- 后台会话有绝对寿命与空闲超时（`AdminSessionTTL`、`AdminIdleTimeout`），用户端只有绝对寿命。`last_seen` 按 `lastSeenEvery` 节流写。
- Lua 脚本会拼出不在 KEYS 里的键，只适用于单实例 Redis（部署就是单实例）；要上集群先改脚本。
- 登录失败计数按账号跨用户端与后台共用（邮箱不存在时用邮箱哈希）：先原子占名额再验口令，窗口内第 11 次起口令对也 429；成功清零，没有结论的结果退回名额（`panel/internal/module/auth/service/login.go`）。`pandora admin reset-password` 成功后调 `ClearLoginFailures`。
- 登录失败审计记 anonymous，被撞账号只作 ResourceID；同一邮箱或同一 IP 在窗口内只记一条（`loginFailed`）。
- 邮件链接免密登录（`panel/internal/module/auth/service/mail_link.go`，`signup.mail_link_login` 开且配好发信才可用，否则 403；降级开关 `notify.email`（邮件投递）关着时第 1 步回 503，只看设置）：第 1 步读开关用 `SignupWithoutSecret`（不解封 secret）；链接拼在 settings 的 `SiteURL` 上（主域名），令牌不绑域名（旧域名上的 hash 路由照常能用）；令牌一次性、15 分钟、Redis 只存哈希、同一用户只留最新一条、签发时记凭据纪元（之后改密、停用、后台改邮箱、注销即失效）；第 1 步开了人机验证时先过人机验证（auth 经 `MailLinkCaptcha` 端口调 identity 的 `VerifyCaptcha`，action `mail_login`，放在限频之前），再按邮箱 15 分钟 3 次限频，邮箱存不存在回同样的响应；第 2 步与快捷登录一样建用户端会话（`amr` 记 `mail_link`），管理员不能用。
- AI 运维令牌（`panel/internal/module/auth/service/api_tokens.go`，表 `admin_api_tokens`，迁移 00259）：给管理员自己的 AI 走 MCP 用，运维令牌 `pdmcp_`、客服令牌 `pdsup_` 前缀加 32 字节随机，库里只存 SHA-256（连前缀一起算）；范围只读、可写或客服（`support`，00261，设计来自机场主的 PR #372；另用前缀是为了让只认 `pdmcp_` 的旧程序回滚后把它一律当无效，而不是当只读令牌），1–90 天必有到期，每个管理员同时最多 10 枚，签发时在管理员行锁里核这个会话并取它的纪元（不单独读最新纪元），推进纪元的 `revokeSessions` 先推进、再拿同一把锁把他的令牌在库里记成吊销（Redis 丢了纪元也不复活），手动吊销当场失效；只有登录会话能建、能吊销（`/v1/api-tokens`），令牌建不了令牌。`Authenticate` 不认 `pdmcp_` 令牌，只有 `POST /v1/mcp` 验它。令牌发起的请求在后台引擎上过 `APITokenGate`（`handler/api_token_gate.go`）：照 prod-admin skill `routes.json` 的 refuse 一律拒（另加 `/api-tokens`、`/mcp`、`/events` 与会回明文签名密钥的 `POST /plugin-hooks`），范围的规则只在 `APITokenScopeAllows`：只读令牌只能 GET 与那两条只读 POST，客服令牌是放行名单 `apiTokenSupportRoutes`，只有列工单、读工单、回复、改状态四条，写请求正文里有非空密钥类字段就拒（按 Unicode 折叠匹配键名，与 encoding/json 绑字段一致）；守卫 app 的 `TestAdminOpRoutesExistOnAdminEngine/api_token_gate`。审计 `auth_context` 记 `api_token`（00260）。
