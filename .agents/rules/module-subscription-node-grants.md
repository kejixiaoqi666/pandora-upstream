---
globs:
  - "panel/internal/module/subscription/service/node_grant*.go"
  - "panel/internal/module/subscription/repo/node_grants*.go"
  - "panel/internal/module/subscription/handler/node_grants.go"
  - "panel/internal/module/subscription/model/node_grant.go"
---

# 订阅模块：独立节点授权绑订阅

锁序总则在 `module-subscription.md`「锁序」，下面是授权绑订阅的那几条。

## 锁序：独立节点授权

- 独立节点授权绑订阅（节点购买履约 `ApplyNodePurchase`、用户端改绑 `BindMyNodeGrant`、后台建授权与改绑）写之前都经 `lockGrantTarget` 锁住目标订阅（FOR NO KEY UPDATE，与后台终止、分销销毁同一行锁）再按锁后的状态判断：履约与后台不能 `StateEnded`，用户端改绑要 `StateLive`；终止在这把锁下关续费窗口并解绑授权，不锁就可能把授权绑回刚终止的订阅、让它以 grant_only 回到名单（守卫 `TestNodePurchaseAfterTerminatePG`）。锁序对所有路径成立：先锁订阅、后锁授权行，已锁授权行之后不再锁任何订阅。终止、分销销毁先锁订阅再解绑授权；节点购买的建单（`LockNodePurchase`）与履约（`ApplyNodePurchase`）都经 `lockNodePurchaseSubs` 把原来那份与名下能放这个节点的各份（`grantBindTargets`，不加锁读出的候选）用一条语句按 id 升序锁齐（`repo.LockUserSubscriptions`），再锁授权行（`ActiveNodeGrantFor`）；建单把锁过的那组 id 放进返回的 ctx（`lockedPurchaseKey`），零应付单在同一事务里履约时只重锁那一组、不再枚举候选（授权行已锁，再锁建单后新开的订阅就反序，守卫 order 的 `TestZeroPayNodeOrderNewSubDuringCreatePG`）；用户端改绑与后台改绑（`UpdateNodeGrant`）先不加锁读出授权（`NodeGrantByID`），锁住目标订阅，再 `LockNodeGrant` 复核授权仍属这个用户、仍有效、目标不是它当前绑的那份（后台读时已在目标上、锁住时被改走的回 409 让管理员刷新，守卫 `TestAdminRebindConflictsWhenGrantMovedAfterReadPG`）；建节点购买单（order 的 `CreateNodeOrder`）取价时不加锁读授权（`NodeGrantHolding`），定好放进哪一份后经 `LockNodePurchase` 按上面的顺序锁齐订阅、再锁授权行，order 与取价时比对，变了回 409，零应付单随后在同一事务里当场履约（`ApplyNodePurchase` 重入已持有的锁，不会在锁授权之后再锁新的订阅；履约改放时才锁正在用的那份会与用户改放「先锁目标、后锁授权」反序、确定性 40P01，守卫 order 的 `TestZeroPayRenewalRebindLockOrderPG`）。反序时改绑对履约 40 轮 39 轮死锁、被牺牲的是履约；零应付建单取价就锁授权时，对终止 20 轮 20 轮、对改绑 20 轮 19 轮死锁。守卫：`node_grants_lock_pg_test.go` 的两个并发用例、order 的 `TestZeroPayNodeOrderRacesWithoutDeadlockPG`
- 单买节点履约改放（待拍板第 90 项，Puck 12-01 定 A；新买同一口径、第 91 项；`service/node_grant_purchase.go`）：
  - 原来那份：续费是订单上记的（= 下单时授权放的那份），新买是订单上选的；00143 之前的遗留单（订单上没记）沿用这个节点上旧授权放的那份（`purchaseOrigin`）。履约先把它与候选按 id 锁齐（见上面「锁序」），锁后用 `bindingUsable` 判它能不能用：生效中的能（生效中流量用完只是暂停；最后一期用完的也能，见第 91 项）；过期的看冻住的最后一期用完没有（`repo.TrafficExhausted`，与名单、扣量、拉取同一个 `trafficQuotaSubCond`）；续费窗口已关的同样只看冻住的流量（第 97 项：关窗不算用不上），但要链接还算数（`repo.ClosedLinkUsable`：有有效凭据——关窗时绑着授权的不吊销链接，之后授权到期也不吊销——且没有明确终止过，即没有一条凭据因后台终止 `admin_terminated` 或分销销毁 `reseller_destroyed` 被吊销；旧版后台能给终止过的订阅换链接，留下的有效凭据不算，守卫 `TestBindingUsableRejectsTerminatedWithLegacyCredentialPG`；注销账号 `account_deleted` 吊销的一并算终止，防御用；自然关窗 `renewal_window_closed` 与换链接 `rotated` 不算，守卫 `TestBindingUsableKeepsNaturalCloseAfterRotationsPG`（关窗吊销后后台、用户各换一次仍能用，原因表放宽到「除 rotated 都算」会红）；关窗时没有授权的，链接已吊销，所以不能）。已吊销的凭据行，尤其 `admin_terminated`、`reseller_destroyed`，是「终止过」的唯一依据：保留期任务、手工修数都不许删，只有 `purge_user_data` 删用户时连同订阅一起删完的除外。终止时已经没有有效凭据就不会留下 `admin_terminated` 行（现在只有「关窗、凭据已吊销、只剩授权」的那份会这样，`HasTerminateLeftovers`），这时靠 `rotateLocked` 的关挡住再签凭据：终止已解绑全部授权，授权也绑不回去（后台绑授权 `checkAdminGrantBind` 拒绝已停用的，节点购买的 `bindingUsable` 要有效凭据），关窗又不在服务，换链接回 `ErrRotateWhileEnded`。旧版（朋友版 2ede493c 到 39edd25b）产生不了「终止时没凭据、之后又签了凭据」：订阅建出来就签一条凭据（`provisionAt`），换链接在同一事务里先吊销再签新的，不补签的吊销只有关窗、注销、终止三处，都伴着关窗，关窗后不会再开；旧版终止又一律拒绝已关窗的（expired 且 `renewal_closed_at` 非空回 `ErrAlreadyTerminated`，分销销毁同），所以旧版终止时总有一条有效凭据，必定留下终止原因的吊销行；也没有迁移吊销或删除凭据（只有 purge）。另外，不看它此刻还有没有有效授权，续费单待付期间授权到期的，付款时原来那份照样能用（守卫 order 的 `TestNodeRenewalGrantExpiredAfterClosePG`，含链接已吊销的对照）。
  - 用不上时改放到 `alt`：锁后重读 `grantBindTargets`（状态与套餐资格都按锁住的行，等锁期间换成不合格套餐或停用的不选，守卫 `TestNodePurchaseRecheckRebindTargetAfterLockPG`），取锁住了的第一份（到期最晚的在前，与新买不选时的缺省同口径）。一份都没有时：没停用的照放原来那份（等用户续套餐或改放），停用的不放（`purchaseLocks.target`）。
  - 续费：顺延后授权还放在原来那份上（下单后没被用户自己改放走）或还没放进任何一份时按上面放；改放经 `rebindNodeGrantLocked` 写审计 `node.grant_rebind_renewal`（`from_subscription_id` / `to_subscription_id`）、推名单纪元。新买：新授权直接放进改放到的那份，另写审计 `node.grant_rebind_purchase`（`from_subscription_id` 是订单上选的、`to_subscription_id` 是实际放进的）。遗留单同样改放（改前拿改放目标去比旧授权放的那份，对不上就不放，守卫 `TestLegacyNodePurchaseRedirectsPG`）。
  - `ApplyNodePurchase` 返回授权最终实际放着的那份（含下单后用户自己改放走的；长期有效的授权不动、返回 nil），order 把订单的 `subscription_id` 改成它（订单与授权记同一份，守卫 order 的 `TestNodeRenewalAfterManualRebindRecordsActualPG`）。只在锁后确认原来那份用不上才改放，不在锁之前改写。
  - 报价侧 `NodeRenewalNotice`（不加锁，口径与履约一致）：原来那份生效中、最后一期流量用完（`TrafficExhaustion.UntilEnd`：用尽的行没有期末或期末不早于订阅期末，不会再滚动，过期后冻住的也是这一期）回 `traffic_used_up`，履约不改放（第 91 项，Puck 12-01 定 A）；原来那份用不上、名下也没有生效中能放这个节点的那份回 `no_live_plan`（第 90 项）；其余能用。order 的续费报价据此带 `renewal_needs_plan` 与 `renewal_needs_plan_reason`。
  - 守卫（都走真实建单与付款回调，改前红、改后绿）：order 的 `TestNodeRenewalRebindsFromExhaustedPG`、`TestNodeRenewalWindowClosedPG`（关窗有流量留在原来那份、用完才改放）、`TestNodeFirstPurchaseRedirectPG`、`TestNodeRenewalLastPeriodUsedUpPG`；改放后线路、名单 UID、扣量都落到新那份的整链回归 `TestNodePurchaseRebindServesNewSubPG`。
  - 用户端「我的独立节点」的状态（不限额的授权，`grantServing`；带限额的见 `module-subscription-grant-traffic.md`「独立节点单独计流量」）：生效中的看本期流量；不在生效期的（过期或关窗）按名单 grant_only 一支同一个判断（`MyNodeGrants` 对绑着有效授权、不在生效期的那几份批量调一次 `grantOnlyServing`），冻住的流量用完显示暂停（守卫 `TestMyNodeGrantFrozenExhaustedPausedPG`）。
  - 加锁的语句条数与名下订阅份数无关（`repo.LockUserSubscriptions` 一条语句锁齐，守卫 `TestNodePurchaseLockStatementCountPG`）。

## 删节点时的授权

- 删节点时的授权（`service/node_grant_delete.go`，只由 order 的 `WindDownNodeSales` 在删节点事务里调）：`NodeGrantsOnNode`（没收回的，含到期未翻状态的，不加锁）给算退款用；`NodeGrantPriorEnds` 给每个用户上一条已结束授权的结束时刻（之后履约的购买单才属于现在这条）；`RevokeNodeGrantsOnNode` 一条 UPDATE 收回这个节点上全部没收回的授权，每条审计 `node.grant_revoke`（`reason = node_deleted`），提交后推名单纪元，返回收回的行供 order 核对与算钱时读到的一致。`NodeGrant` 视图带 `OrderID`。节点购买履约 `ApplyNodePurchase` 返回实际加上的那一段（`NodePurchaseApplied`：授权 id、起点 = 新开时的付款时刻或续费时的原到期、终点 = 履约后的到期；长期有效的授权上什么也没做时第二个返回值为假），order 记进 `order_node_periods` 算删节点退款。
