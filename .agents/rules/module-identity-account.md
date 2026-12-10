---
globs:
  - "panel/internal/module/identity/service/admin_edit.go"
  - "panel/internal/module/identity/repo/admin_edit.go"
  - "panel/internal/module/identity/handler/admin_edit.go"
  - "panel/internal/module/identity/service/purge.go"
  - "panel/internal/module/identity/repo/purge.go"
  - "panel/internal/module/identity/handler/purge.go"
  - "panel/internal/module/identity/service/ops_ban.go"
  - "panel/internal/module/identity/service/admin_filter.go"
  - "panel/internal/module/identity/repo/users_filter.go"
  - "panel/internal/module/identity/service/admin.go"
  - "panel/internal/module/identity/service/account.go"
---

# 身份与登录会话：后台改用户与注销

`module-identity.md` 的子领域（分工、账号枚举防护与索引在那份）。

## 后台改用户与注销
- 改邮箱（要原因、撞号 409、改后未验证；同一事务里作废发往旧邮箱的找回码、吊销全部会话并推进纪元，邮件登录链接随之失效；找回第 2 步另核码对应的邮箱仍是用户现在的邮箱）、改显示名与备注（备注只在后台详情出现，审计只记字段与长度）、改邀请人、注销都在 `admin_edit.go` / `referrer.go`，各写一条审计。审计不记明文邮箱：改邮箱只记打码值（`MaskEmail`）与 `auditEmailHMAC`（`InfoHMACIdentity`，前缀 `audit-email:`）。
- 占位邮箱的域名 `deleted.invalid`（任何大小写）在注册、命令行建号、批量生成、后台改邮箱一律拒（`reservedEmail`），否则有人抢注 `DeletedEmail(某人)` 会让那个人注销时撞唯一约束。
- 注销 `DeleteUser` 不可撤销：同一事务里锁用户 → `CommissionVoider.LockForDeletion`（拿 commission 的用户咨询锁）→ `OrderCanceller` 取消全部待付订单（order 释放资源、作废在途支付意图，原因 `account_deleted`；之后到的付款回调走迟到付款挂账，不开订阅、不计佣金）→ `AccountCloser` 停订阅 → `CommissionVoider.VoidForDeletedUser` 作废名下未打款的佣金（10-14 定：冻结中、待复核的条目逐条作废；有已批准待打款的提现就拒绝注销（409），申请中的驳回；驳回后剩下的可提现佣金作废；原因都是 `account_deleted`；已打款、已转余额的不动，口径与锁序见 module-order-commission）→ 解绑 Telegram → 吊销会话 → 作废找回码 → 匿名化（占位邮箱 `DeletedEmail`、清显示名与备注、`status='deleted'`、`deleted_at`）→ 删口令 → 停用他的邀请码 → 插件事件 `user.deleted`（只带 `user_id` 与 `deleted_at`）；审计 `user.deleted` 另记作废条目数 `voided_commission_entries`、条目金额 `voided_commission_pending`、作废的可提现 `forfeited_commission`、驳回提现数 `rejected_withdrawals` 与金额 `rejected_withdrawal_amount`（金额都是 "0.00" 形式的字符串）；订单、账本、佣金与提现记录、审计、邀请关系保留（作废只追加冲回分录、改状态）。不能注销自己与管理员。锁序与别处一致：先用户行（FOR NO KEY UPDATE），再佣金咨询锁（取消待付单会锁他的余额科目，转余额是拿着这把锁再锁余额，所以要先拿），再订单行（与付款结算「先订单、后订阅」同序），再按 id 升序锁订阅行；作废佣金要锁平台收入，放在停完订阅之后（结算先锁库存、券、订阅再锁平台收入）、改占位邮箱之前（那时用户行只是 NO KEY UPDATE，与计提插条目时外键的 KEY SHARE 相容）；改占位邮箱（唯一列）的 UPDATE 放在订阅都停完之后，此时锁才升到 FOR UPDATE，用户自己操作订阅（先锁订阅、再插 actor 指向他的事件行）不会与之互等。界面显示「已注销 #<id 前 8 位>」（`DeletedShortID`，与前端 `shortId` 同口径）。
- 彻底删除 `PurgeUser`（`service/purge.go`，`POST /users/:id/purge`、预览 `GET /users/:id/purge-preview`）：同一事务里先按注销处理（没注销过的调 `deleteUser`），再由 `purge_user`（00118 建，00202、00203 补表）物理清掉非账务数据，`registration_sessions` 由触发器删，两步验证随注销的 `DeleteTOTP` 删；订单、账本、佣金、提现、礼品卡兑换、推荐关系、审计保留（去标识）；`legacy_orders`（迁入的历史订单，不含联系方式）有意保留不动（00202 头注释）。
  - 有持有就不能删（11-30 定；后两项 12-01 定）：他自己生效中的订阅；余额（可用加待付订单冻结的，`OpsWallets.HeldBalances`：取消待付单会把冻结放回余额）；他作为分销商卖出、还在生效的分销订阅（不替他终止客户的订阅）；还有效的付费节点授权（有购买单的，删掉不退钱）。后两项经 `OpsSubscriptions.PurgeHoldings`（subscription 一条 SQL）。预览返回 `active_subscriptions`、`balance`（分）、`reseller_subscriptions`、`paid_node_grants`，并在 `blockers` 写明先去哪处理。
  - 核两遍，都在一个事务里：锁住用户行后核一遍；注销的取消待付单之后、停订阅之前再核一遍（`deleteUser` 的 `beforeClose` 钩子）：取消要等在途的付款结算提交，结算抢先开出的订阅、放回的冻结此刻才看得到，放到注销之后订阅已被停掉、核对恒过。有就 409、整笔回滚。
  - 用例 `TestPGPurgeBlockedByHoldings`、`TestPGPurgeRechecksAfterCancellingPending`、`TestPGPurgeBlockedByResellerAndPaidGrants`；subscription 的 `TestPurgeHoldingsPG`。
- 已注销账号：`SetStatus`、`AdminResetPassword`、`AssignGroup`、改邮箱、改备注、改邀请人一律 409「账号已注销」；别的模块对用户的写入口（order 下单与后台开单、ledger 后台加钱、giftcard 兑换、subscription 后台改订阅）在各自 service 里经 `IsDeleted` 判断、同码同文案 409；ledger 后台扣减不拒（注销账号只能扣减，用于线下退款后冲账）。`IsDeleted` 读时给用户行加共享锁（FOR SHARE）并持有到调用方提交，与注销互斥；调用方必须在事务里第一个调（先于锁自己的行），锁序才与注销一致。commission 对已注销账号：用户端转余额、提现申请，自动转余额，后台批准提现、标记已打款、通过待复核条目一律 409「账号已注销」（无锁的 `AccountDeleted`，各自先锁住会与注销作废冲突的行再读）；后台驳回提现、作废条目照常。计提时已注销的邀请人等同比例 0（跳过、仍占那一级），读的是无锁的 `AccountDeleted`：结算事务那时已持有库存、券等行锁，不能再等用户行锁（理由见 module-order-commission）；批量筛选不带状态时排除已注销，IP 聚类停用跳过已注销。
- 批量封禁 `BulkBan` 复用 `BulkFilter`：至少一个条件；命中人数必须等于预览时的 `expected_total`；一次最多 `BulkBanMax`（500）人，同步执行；自己、管理员、已封禁、已注销跳过并计数；路由要幂等键 `user_bulk_ban`。
- 搜索框（`UserFilter.Query`，用户列表与批量运营共用）也收订阅令牌或整条订阅链接（12-06 定）：`maybeSubToken`（≥16 字符、不含 @ 与空白、不是 UUID）为真时经 `OpsSubscriptions.UserIDBySubToken` 找主人，结果与邮箱、显示名的包含匹配 OR 在一起（`repo.UserListQuery.TokenOwnerID`），认出主人时与按 id 精确查一样不默认排除已注销。subscription 侧（`blocked_token.go`）按 `tokenFromLink` 取令牌、只按 SHA-256 在 `token_hash` 唯一索引上等值查（含已吊销的旧链接），前缀、差一位都查不到。令牌原文不进日志、错误与审计：`userFilterDigest`（批量预览、导出、封禁、群发共用）不按 `maybeSubToken` 整体判，而是把搜索词里每段 ≥16 个令牌字符（`[A-Za-z0-9_-]`）的连续片段换成 `redactedMark`、其余文字照记（`redactTokens`，12-10 定），连着别的文字、链接查询串里带 @ 的也隐去，带百分号编码的词先解到底（多层也解），解出令牌形片段就整词隐去，`corp-example.com` 这类普通词照记；放过邮箱形的整词（只有一个 @、不含 `/ ? = & # :`，改前带 @ 的本来一律照记）与带连字符的 36 位标准 UUID，32 位十六进制与 Xboard 迁入令牌同形，一律隐去。没选「记搜索词的截短哈希」：哈希让邮箱、普通词也读不出，事后查不到按什么圈的人；令牌的未加盐 SHA-256 前缀还能和库里 `token_hash` 对上。守卫 identity `TestPGListUsersBySubToken`、`TestUserFilterDigestRedactsTokenRuns`，subscription `TestUserIDBySubTokenPG`。
