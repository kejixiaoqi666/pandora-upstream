---
globs:
  - "panel/internal/module/commission/**"
---

# 佣金模块

锁序总则（含「佣金各路径的锁序」）在 `module-order.md`。

- 后台提现列表 `GET v1/withdrawals?status=`：逗号分隔多个状态取并集（与订单、工单列表的多状态筛选同写法，handler 拆、service 的 `withdrawalStatusFilter` 校验去重），任一不是 requested / approved / rejected / paid 整体 422 `status`；不带为全部，最多 200 笔。后台「待处理」= requested,approved，「已处理」= paid,rejected。
- 用户端 `GET v1/me/commission`（`MyCommission`）：条目带 `under_review`（`status = pending AND review_required`，用户端写「审核中」）；提现带 `tx_hash`，只有 USDT 方式（`IsUSDTMethod`）且 `paid` 时取 `payout_reference`，其余空串——非 USDT 的流水号是内部对账用，不给用户看。
- 用户端 `GET v1/me/withdrawals/last-payout`（`LastPayout`）：申请提现时预填上一次的方式与收款账号，预填后可改。只取登录的人自己最近一次申请，不往前找；那次被驳回、密文解不开都按没有算（两项空串）。收款账号只从这一个接口给回本人，不加进 `v1/me/commission`，不进日志与审计。
- 可用佣金唯一口径：`available = Available - InFlight - Paid - TransferTotal - ForfeitTotal`（`ForfeitTotal` 是注销时作废的可提现佣金，`commission_forfeitures`）。提现申请 `RequestWithdrawal` 与转余额都先 `LockUser`。提现申请与审批只改状态，打款 `MarkWithdrawalPaid` 才记账。申请中的可以直接打款，等于通过并打款、一个事务做完，审核人记打款人（xiaobai 12-24 定合成一步，后台页面不再有单独的「通过」）；已批准的（以前分两步批的）照常打款、保留原审核人。管理员转完账到记录之间单子是申请中，这时注销账号会把它驳回，之后再记打款回 409。
- 多级分销（后台开关 `commission.distribution_enabled`，缺省关）：先按直接邀请人的比例（含单独设置）算这一单的佣金总额，再按 l1/l2/l3 份额逐级截断到分（`LevelAmount`，库约束 `commission_entries_formula` 同式）；关着时只有第一级、份额 100。上溯 `beneficiaries` 防环、最多 3 级，份额 0 的级、不拿佣金的人（`notEarning`：账号已注销，或被单独设置排除即单独比例 0）都跳过但继续往上，跳过的人仍占他那一级。已注销读 identity 的无锁读 `AccountDeleted`（`Referrals` 端口），不用加共享锁的 `IsDeleted`：计提在结算事务里，那时已持有券与平台收入的行锁，再等邀请人的用户行会与注销（锁用户行后释放他的待付单、碰同一批券）互等；竞态只会让注销提交那一刻的一单仍记给他。读设置时三级合计超过 100 按内部错误（`decodeCommissionDistribution`）。每级一条条目（`UNIQUE (order_id, level)`），各自冻结、同源复核（受益人对购买人）、作废。
- 单独佣金设置 `commission_user_overrides`（属 commission）：NULL 跟全局；比例 0 = 这个人不拿佣金，不论他在第几级（用户 10-14 定，`excludedByOverride`）。整单佣金总额按直接邀请人的单独设置算（`orderTerms` → `termsFor`）；直接邀请人不拿佣金（已注销或被排除）时他的单独设置整条不作数、按全局算，再跳过他只给上级分。只影响以后的订单。后台按邮箱找人走 identity 的精确查找 `FindByEmail`（`Referrals` 端口），不用包含匹配。写操作审计 `commission.override_set` / `commission.override_removed`。
- 提现开关 `commission.withdraw_enabled`（缺省开）与方式白名单 `commission.withdraw_methods`（缺省 alipay，目录见 `settingssvc.WithdrawMethodCatalog`）。关着时（用户 10-14 定，10-16 只剩人民币后即全关）：
  - `RequestWithdrawal` 直接回 `ErrWithdrawDisabled`；白名单照旧管着，开关两种状态都至少要留一种方式（settings 校验回 422 `withdraw_methods`）。读设置时三级合计只在开着多级时查。汇总带 `withdraw_enabled`，用户端据此决定显不显示提现。
  - `settleOne` 解冻时只挂 `commission_entries.auto_transfer_due`（不拿用户锁、不碰余额）；`SettleDue` 解冻完再由 `autoTransferDue` 逐条在单独的事务里转（`autoTransferOne`，锁序见上），转失败标记留着、下一轮重试；提现已重新打开时只清标记不转（用户自己提现或转余额）。转的金额取这条佣金与当前可用佣金里小的那个，可用为 0（用户自己转走了）只清标记；`commission_transfers.entry_id` 唯一兜底，审计 `commission.auto_transferred_to_balance`。
  - 关闭前已经解冻的佣金不挂标记、不自动转，由用户自己点「全部转入余额」（用户端提示写明）。
- 注销作废（用户 10-14 定：账号注销时名下未打款的佣金作废、申请中的提现驳回；有已批准未打款的提现时不许注销），identity 的 `DeleteUser` 经 `CommissionVoider` 端口在同一事务里调 `VoidForDeletedUser`（app 的 `commissionVoidAdapter` 适配）：
  - 有已批准待打款（`approved`）的提现就整笔拒绝注销（`ErrApprovedWithdrawalPending`，用户 10-14 定：管理员可能已线下打款）；申请中（`requested`）的驳回，`reject_reason = account_deleted`，复核人记执行注销的管理员；提现只改状态不记账，驳回后钱回到可提现。
  - 他作为受益人的 `pending` 条目（待复核与否）逐条作废：`commission_voided` 冲回计提（借 待结 / 贷 平台收入 main，来源是条目、按来源唯一），`status = voided`、`void_reason = account_deleted`，复核人记执行注销的管理员。
  - 清掉他条目上的 `auto_transfer_due`。
  - 按唯一口径算剩下的可用佣金（已含驳回退回的），为正就记 `commission_voided`（借 可提现 / 贷 平台收入 main，来源 `commission_forfeiture`），写 `commission_forfeitures`（只追加，每人最多一行，`commission_forfeitures_user_key`）。可提现是池、不按条目扣，说不清哪条被提走了多少，所以这部分不改条目状态（已解冻的条目仍是 `available`），口径减去作废合计。
  - 已知窗口（概率很低，暂不处理）：冻结期为 0 天时，解冻任务若恰在注销提交前几毫秒把并发计提的新条目解冻，这笔会进已注销账号的可提现。之后出钱入口都 409、钱出不去，而 `UNIQUE (user_id)` 挡住补作废；真遇到要人工处理，改法是放宽这条唯一约束、允许补一行。
  - 已打款的提现、已转余额的钱不动；做完后他的待结、可提现佣金科目都为 0；再调一次全 0。科目余额不够冲回时回 409 让管理员先核对账本，不跳过。
  - 之后不再出钱：转余额、提现申请、自动转余额（`autoTransferOne`）、后台批准提现、标记已打款、通过待复核条目都回 409 `ErrAccountDeleted`「账号已注销」（无锁的 `AccountDeleted`，各自已锁住用户咨询锁、提现行或条目行再读，注销的作废一定排在它们提交之后）；后台驳回提现、作废条目照常。
  - 注销提交那一刻才由并发结算计提、没赶上作废的条目：`settleOne` 解冻时读到受益人已注销，不解冻、转人工复核（原因「受益人账号已注销，请作废这条佣金」），由后台作废（作废要记复核人，解冻任务里没有）。
- 收款账号按方式校验（`ValidatePayoutAccount`：TRC20 base58check、ERC20/BEP20 EIP-55），仍用 Sealer 密封；USDT 打款的流水号是交易哈希（`ValidatePaidUSDT`），实付 USDT 数量只记录，面板不发起任何链上转账。旧申请的方式是 `other`，只显示、不可选。
