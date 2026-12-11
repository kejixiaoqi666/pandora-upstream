---
globs:
  - "panel/internal/module/identity/service/trace*.go"
  - "panel/internal/module/identity/handler/trace*.go"
  - "panel/internal/module/identity/service/ops_access*.go"
  - "panel/internal/module/identity/handler/access_export.go"
  - "panel/internal/module/identity/service/ops_risk.go"
  - "panel/internal/module/identity/handler/ops_risk.go"
  - "panel/internal/module/identity/service/invite.go"
---

# 身份与登录会话：溯源总览与后台安全读路径

`module-identity.md` 的子领域（分工、账号枚举防护与索引在那份）。

## 溯源总览
- 读服务在 `service/trace.go`（编排）与 `trace_merge.go`（纯函数），类型在 `trace_types.go`；两路数据：审计经 `auditOps.TraceIPs` / `TraceUsers`，拉取日志经端口 `TraceFetches`（subscription 实现，`UseTraceFetches` 注入，`MissingPorts` 会列）。两路 HMAC 盐不同，按解封后的明文（`normTraceIP`）合并，不比哈希。
- IP 排行：两路各取头部 `TraceScanIPs`（5000），拉取一路额外带回审计头部 200 个 IP，审计一路再补拉取头部 200 个里缺的（`Limit 0` + `ExtraIPs`）；任一路独立 IP 数超过 5000 时概览的独立 IP 数是估算（`DistinctIPsApprox`）。UA 种类两路相加不去重；关联账号每路明细最多 20 个，超了 `AccountsCapped`。
- 账号排行：缺省按关联 IP（两路 IP 合并去重）；共用 IP 只在各自一路内判断再按明文去重；按「机房命中」排时只在关联 IP 选出的候选里重排。
- IP 只给打码串（`maskIP`：IPv4 `a.b.*.*`，IPv6 前两段加 `:*`，前端 `users/RiskTab.tsx` 的 `maskIp` 同口径）与「显示」令牌：`base64url(Seal("unix|ip", AAD "identity.trace_reveal:"+管理员 id))`，2 小时有效，换管理员解不开。`TraceReveal` 先写 `security.source_ip_viewed`（`data.view = trace`，`data.filter` 里是 `masked` 与 `ip_hash`：`traceAuditIPHash`，与审计 ip_hash 同口径）再返回明文，审计写不进去就不给明文；令牌失效（篡改、过期、别的管理员签发）回 422 `fields.token`、不写审计。用例在 `trace_reveal_test.go`（假 auditOps）与 `trace_reveal_pg_test.go`。
- 路由 `GET /v1/trace/{ips,subscribers,accounts,reveal}` 挂在后台安全页同组，只要 `RequireAuth`；window / sort 的取值在 service 校验（422 `fields.window` / `fields.sort`）。

## 后台安全读路径（`service/ops_*.go`）

- 访问明细 `AccessLog` 的分类除 `accessCategoryRules`、`other`、`subscribe`、`blocked` 外还有 `audit`（`accessAuditOnly`）：只取审计一路、不按前缀筛，不并拉取与被拦截，给后台溯源卡的「最近操作」用（假后端 `KNOWN_CATEGORIES` 同步）。
- 访问明细 `AccessLog`：按账号筛选时给 audit 传 `TargetActions: [auditsvc.ActionLoginFailed]`，冲着这个账号的匿名登录失败也列出；匿名登录失败的被试账号由 `accessTarget` 取（操作者为空、动作 `user.login_failed`、对象 user），放进 `TargetUserID` / `TargetUserEmail`，与操作人邮箱同一次 `Emails` 查完；别的匿名事件（如 `session.refresh_reuse`）不挂到人身上。登录失败的动作代号只有 audit service 的 `ActionLoginFailed` 一份（auth 写、identity 读都用它）。访问分类 login 含 `user.login`（及 `user.login_failed`）、`auth.quick_login`、`auth.mail_link_login`（`accessCategoryRules`，假后端 `CATEGORY_RULES` 同步），「看登录记录」才不漏快捷登录与邮件链接登录。守卫 `ops_access_test.go` 的 `TestAccessTarget`、`ops_risk_pg_test.go` 的 `TestPGAccessLog`。
- 用户画像 `UserProfile`：每个 IP 读时 `locate` 出归属地与网络类型；近 90 天与别的账号共用（`Accounts > 1`）时按 `clusterRisk` 给 `Risk`（与风控聚类同一条规则），顶层 `Risk` 取最高一档（`higherRisk`）。`users.risk_level` 列已删（00067）。
- 访问日志导出 `ExportAccessLog` 写 `security.access_exported`：按 IP 筛时 `data.filter` 只记 `masked` 与 `ip_hash`（同 `TraceReveal`），不记明文 IP。守卫 `ops_access_export_pg_test.go`。
- 读访问明细、聚类列表、画像**不记** `security.source_ip_viewed`（用户 10-21 定：访问日志 5 秒轮询会把审计刷满；代价是事后查不到谁翻看过用户 IP）。只有溯源总览「显示」明文 IP 记（见上一节 `TraceReveal`）。守卫 `ops_risk_pg_test.go` 断言读画像后计数为 0。
- 给用户端看的邮箱打码只有 `MaskEmail`（`invite.go`）一套：邀请记录与 commission 的佣金来源（`From`）都经它；已注销账号的占位邮箱（`DeletedEmail`，`reservedEmail` 判）写「已注销的账号」（`DeletedAccountLabel`），用户端不露占位邮箱、也不给别人的短 id（后台另写「已注销 #短id」）。notify 的管理员群组提醒与 report 的流量排行各有自己的后台打码，不给用户看。
