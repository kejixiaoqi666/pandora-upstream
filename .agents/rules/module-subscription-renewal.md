---
globs:
  - "panel/internal/module/subscription/service/renew*.go"
  - "panel/internal/module/subscription/service/stack*.go"
  - "panel/internal/module/subscription/service/extend*.go"
  - "panel/internal/module/subscription/service/provision*.go"
  - "panel/internal/module/subscription/service/plan_change*.go"
  - "panel/internal/module/subscription/service/expire*.go"
  - "panel/internal/module/subscription/service/terminate*.go"
  - "panel/internal/module/subscription/service/close*.go"
  - "panel/internal/module/subscription/service/admin*.go"
  - "panel/internal/module/subscription/service/period*.go"
  - "panel/internal/module/subscription/service/trial*.go"
  - "panel/internal/module/subscription/service/state*.go"
  - "panel/internal/module/subscription/service/customer*.go"
  - "panel/internal/module/subscription/service/read*.go"
  - "panel/internal/module/subscription/repo/expire*.go"
  - "panel/internal/module/subscription/repo/trials*.go"
  - "panel/internal/module/subscription/repo/subscriptions*.go"
  - "panel/internal/module/subscription/handler/admin*.go"
---

# 订阅模块：到期、续费与后台改订阅

## 到期与续费窗口
- `RenewalWindow` = 30 天（`service/types.go`）；`ExpireDue`：到期改 `expired`（不动凭据）→ 满窗写 `renewal_closed_at` 并吊销凭据，绑着有效独立节点授权的不吊销（`SubscriptionsWithActiveGrants`，第 97 项：链接能不能拉由拉取按名单口径现判）（`service/expire.go`）
- 两类套餐（catalog `Plan.Kind`）：流量落在哪一行一律按套餐类型判断（`trafficPeriod`：订阅 → cycle，一次性 → total），开通、换套餐、叠加、续费重建配额前先 `withKind` 把版本里跟着套餐走的那条流量定义（cycle 或 total）的 period 改对，不信版本里存的 period；day / month 是独立滚动窗口，原样保留（都改成 cycle 会折成多条同周期定义、建配额撞唯一键）（`service/internal.go`）
- 期末 `PeriodEndFor`：订阅按周期；一次性有天数 = 起点 + N 天，永久 = 远期哨兵（`IsPermanent` 判断，50 年以上）（`service/period.go`）
- 续费 `Renew`：只许订阅套餐（一次性回 `ErrRenewOneTime`）；提前续接 `RenewalBase`，版本与配额不动，新周期开始时由配额滚动切到套餐当前版本；过期恢复当场切到当前版本并 `rebuildQuotas`（清已用与送的量）（`service/renew.go`、`service/plan_change.go`）
- 叠加 `Stack`：只许一次性套餐、同一个套餐（版本须属于它）；total 行上限加上新版本的流量（饱和加，新版本不限就置不限），已用与送的量不动、不写重置日志；期末 `StackEnd`（原来永久就不变、新价永久则永久、否则 max(原到期, now) + N 天）；版本切到下单时的当前版本；已过期没停用的恢复成 active；事件 `renewed`（payload `mode: stack`）（`service/stack.go`）
- 换套餐 `ChangePlan` 可以跨类型，周期从现在起按新价重开，`rebuildQuotas` 按新版本重建（`service/plan_change.go`）
- 延期 `Extend`：救回折算 cycle 上限、走过到期日重对齐 day/month（`service/extend.go`）
- 开通 `Provision`：按套餐类型建 cycle 或 total 流量行（`service/provision.go`）；注册试用 `GrantSignupTrial` 与它共用 `provisionAt`（指定起止），不建订单、不计佣，每人终身一次（`subscription_trials` 主键，只追加），套餐不可用时记日志跳过（`service/trial.go`）
- 试用标记（用户 10-21 定）：用户端 `MySubscriptions` 按本人一次 `repo.TrialSubscriptionIDs`（按 `subscription_trials.user_id` 主键）填 `IsTrial`，DTO `is_trial`；不放进 `summarize`，免得 order、giftcard 的 `ByUser` 每次多一条 SQL（`service/customer.go`、`repo/trials.go`）。后台用户详情、用户列表经 `AdminSubs`（`service/admin_reads.go`）整页一次 `TrialSubscriptionIDs` 批量填 identity `AdminSub.IsTrial`（DTO `is_trial`，列表与详情同一入口）
- 后台终止 `AdminTerminate`（`service/terminate.go`）：续费窗口已关的，还有有效凭据或绑着没收回的授权（`repo.HasTerminateLeftovers`）时照常终止（吊销、解绑、通知名单）：自然关窗时绑着有效授权的不吊销链接（第 97 项），还在服务，后台要能停掉它；都没有了才回 `ErrAlreadyTerminated`（守卫 `TestAdminTerminateAfterNaturalClosePG`；两样残留各一例 `TestAdminTerminateEachLeftoverPG`）。终止过、又被旧版后台换出有效凭据的历史订阅，同样能再终止一次把凭据清掉。分销销毁 `ResellerDestroy` 不受影响：分销订阅不走 grant_only、关窗时照常吊销
- 注销账号 `CloseUserSubscriptions`：identity 在注销事务里调，生效中的改 expired（到期截到现在）、关续费窗口、吊销全部凭据，提交后通知名单（`service/close.go`）
- 后台直接改：`AdminSetPeriodEnd` 只改生效中的到期时刻（晚于现在、10 年内，不折算流量），`AdminSetQuotaLimit` 按「指标 + 周期」改一行当期上限（0–10 TiB 或不限，下个周期滚动按套餐当前版本重设）；都要原因，各写一条订阅事件（`period_end_set` / `quota_limit_set`，状态不变）与审计，并推实时变更（`service/admin_edit.go`）
- 后台改订阅（改到期、改上限、加时长、加流量、重置流量、改设备数、换链接）一律经 `lockForAdmin` / `rejectDeletedOwner`：先不加锁读出属主，经 identity 的 `IsDeleted`（给用户行加共享锁）拒已注销账号 409，再锁订阅行（`service/internal.go`）。给 order/giftcard 的写方法（Provision、Renew、Extend 等）不在这里判断：注销时待付订单已在同一事务里取消，order、giftcard 在各自事务开头判断。

## 后台换套餐与彻底删除的持有

- 后台给订阅换套餐（`AdminChangePlan`）：目标套餐已删除回 422（`plan_id`「这个套餐已删除，不能换过去」），用例在 `TestPGAdminChangePlan`。
- 彻底删除的持有（`service/admin_reads.go` 的 `PurgeHoldings`，实现 identity 的 `OpsSubscriptions.PurgeHoldings`）：一条 SQL 数他名下还在生效的分销订阅（口径同 `StateAt` 的 live，待激活也算）与还有效的付费节点授权（`order_id` 非空、active、长期或没到期）；`AdminSubs` 不含分销订阅，所以单列。用例 `TestPurgeHoldingsPG`。
