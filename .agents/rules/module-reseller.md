---
globs:
  - "panel/internal/module/reseller/**"
---

# 分销模块（reseller）

- 属主表只有两张（迁移 00147、00150）：`reseller_applications`（申请历史，只追加加审核时改状态；部分唯一索引 `reseller_applications_one_pending` 保证每人同时至多一条待审，`reseller_applications_review_shape` 钉住「待审没有审核时刻、只有驳回带原因」）与 `resellers`（审核通过的分销商，主键 user_id）。本模块只记「谁是分销商」：订阅归 subscription、订单与退款归 order、余额归 ledger、设置归 settings，都经 `service/service.go` 里的端口调属主 service，不碰别人的表。
- 申请 `Apply`（`service/customer.go`）：总开关开着、账号没注销、还不是分销商、没有待审的才收；先查再插，并发由部分唯一索引兜底（repo 翻成 `ErrPendingExists` → 409）。联系方式 1–100 字、渠道 ≤500、预计销量 ≤100（与库里 CHECK 同值，`hasControl` 拒控制字符）。路由按账号每小时 5 次（`applyPerHour`，键 `reseller_apply`）。审计只记有这件事，不记联系方式（个人数据）。
- 审核 `Approve` / `Reject`（`service/admin.go`）：锁申请行（`lockPending`）、带旧状态条件改（`ReviewApplication` 的 `status = 'pending'`），通过时拒已注销账号，并 `UpsertReseller`（以前通过过、后来暂停的改回 active，品牌名与备注保留，专属折扣与每天上限按这次填的覆盖）。通过时可一并定专属折扣与每天上限（`ApproveInput`，请求体可省，省掉或 null 跟统一值；C1a，用户 11-30 定）：折扣只许 0 到当时的统一折扣，不能比统一折扣更优惠（下限 0 = 按零售价，与库约束、统一折扣的下限同值，负数等于加价），上限 1–2000，超范围 422、申请仍待审；用例 `TestApproveWithOwnTerms`、`TestApproveDefaultsFollowUnified`。之后在「分销商」里单独改专属折扣（`AdminUpdateReseller`）同一口径（用户 11-30 定，取代 11-13 的「手动改到 7 折」），两处共用 `ownDiscountProblem`，前端 `logic.ts` 的 `discountProblem` 与假后端同字；只拦改动：值没变（存量里 Q11 之前设的比统一更优惠的、或统一折扣后来调低了的，弹窗原样带回）不拦，改成别的值才要满足当时的统一折扣，库里的存量不动；用例 `TestResellerOwnDiscount`；驳回原因选填 ≤200 字、给申请人看。后台审核不看总开关。
- 状态只有 active / suspended：分销中心的写入口（开、续、销毁、换链接）经 `requireActive`，暂停的回 403；只读入口（总览、列表、用量、可选套餐）经 `requireReseller`，暂停的照常能看，已卖出的订阅照常能用。后台 `AdminUpdateReseller` 改状态、备注（≤200）、专属折扣、专属每天上限，同值不写不审计。
- 折扣：万分比，生效值只在 `discountOf`（`service/center.go`）算：设了专属折扣 `resellers.discount_bp` 用它，NULL 跟 settings 的统一折扣 `reseller.discount_bp`。两者都是 0–9000（上限只有 settings 的 `ResellerDiscountBPMax` 一处，reseller 与 order 都引用它，与库约束 `resellers_discount_bp_check` 同值，最多打一折；order 的 `bpScale` = 10000 只是万分比的分母）；后台 PATCH 的 `discount_bp` 不传 = 不改、null = 跟统一折扣。改折扣只影响之后的开、续，已付的单不动。总览 `MyReseller` 给分销商看的也是生效值。
- 每天上限：生效值只在 `dailyLimitOf`（`service/center.go`）算：设了 `resellers.daily_limit`（迁移 00188，CHECK 1–2000）用它，NULL 跟 settings 的 `reseller.daily_limit`；开通 `Open` 传给 order、总览 `MyReseller` 显示的都是生效值。后台 PATCH 的 `daily_limit` 同折扣三态（不传 / null / 整数）。
- 品牌名 `SetBrand`：分销商自己设，≤40 字、不许控制字符，空串 = 用套餐名；暂停中也能改。它是分销订阅在 App 里的配置名，经 subscription 的 `ResellerBrands` 端口（`BrandName`，app 的 `wire.go` 用 `UseResellerBrands` 注入）在拉取时现读，分销订阅的配置名绝不带站点名（subscription `resellerProfileName`）。
- 设置是 settings 的 `reseller` 组（`settings/service/reseller.go`，`ResellerSettings`）：`reseller.enabled`（缺省关）、`reseller.discount_bp`（缺省 0）、`reseller.daily_limit`（缺省 200，1–2000，站点时区每天每人新开份数，`dayStart` 按 `Site().Timezone` 算零点）。每次现查、不做快照。
- 总开关 `reseller.enabled` 关着：`Apply`、`Open`、`Renew` 回 403「分销暂未开放」；销毁、销毁预估、换链接、改品牌名、只读入口与后台审核不看它（销毁不看开关见 `module-order.md`「分销销毁」）。
- 交给 order 的（`Orders` 端口，规则在 order 侧 `order/service/reseller.go`）：批量开 `OpenResellerBatch`（每批 1–200 份，咨询锁 `order:reseller_opens:<用户 id>` 后数今天开过的份数）、批量续 `RenewResellerBatch`、销毁退款 `DestroyReseller` 与预估 `PreviewResellerDestroy`。分销单 channel = reseller、只用余额、不收券、不过购买限制、不计佣，整批一个事务。退款规则只写在 `module-order.md`「分销销毁」「销毁前的预估」，这里不重复。
- 交给 subscription 的（`Subscriptions` 端口）：开之前 `ResellerReady`（分销专用订阅域名没配回 `ErrResellerDomainMissing`）、续费按链接解析 `ResellerResolveLinks`（有认不出的整批 422，错误里只露每条链接末尾 8 个字符）、换链接 `ResellerRotate`（只许 `StateLive`）、列表 / 计数 / 用量 / 可选套餐。
- 幂等：开、续、销毁、换链接四个写路由挂 `k.Idempotency`（作用域 `reseller_open` / `reseller_renew` / `reseller_destroy` / `reseller_rotate`）。动钱的三个在业务事务里经 `withReply` 调 `idem.Complete` 录响应（与扣钱同一事务提交，重试只拿录下的响应，不会再开一批、再扣一次）；重放响应与首发用 handler 里同一个转换函数（`openedReply` 等）。换链接由幂等中间件事后录响应。
- 审计（`service/service.go` 的 `Action*`）：`reseller.applied`、`reseller.approved`、`reseller.rejected`（资源 `reseller_application`）；`reseller.status_changed`、`reseller.note_changed`、`reseller.discount_changed`、`reseller.daily_limit_changed`、`reseller.brand_changed`（资源 `user`，带前后值）；与业务写同一事务。开、续、退款的审计由 order 写（`order.reseller_opened`、`order.reseller_renewed`、`order.reseller_refunded`），设置改动由 settings 写 `settings.reseller_updated`。
- 看板与侧栏的待审数只经 `PendingApplicationCount`（report 的 `Resellers` 端口），与申请列表里的 `pending` 同口径。
