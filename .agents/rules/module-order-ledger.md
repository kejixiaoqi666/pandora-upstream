---
globs:
  - "panel/internal/module/ledger/**"
---

# 账本模块

锁序总则（含「科目怎么加锁」）在 `module-order.md`；佣金在 `module-order-commission.md`。

- 账本与佣金：
  - 后台余额流水（只读，用户 10-21 定）：`GET v1/users/:id/balance-entries`（ledger handler，只要 RequireAuth；`pagination.Parse` 缺省 20、上限 100），响应 `{ entries: [{ id, kind, delta, balance_after, memo, order_id|null, at }], total }`，金额整数分。与用户端钱包 `GET v1/me/balance`（`repo.History`）是同一个科目（`user_balance`）的同一批分录、同一顺序：都按分录 id 倒序。为什么按 id 不按 created_at：分录 id 是插入时库里生成的 uuidv7，而插入一定在拿到科目行锁之后（`post`：`lockAccounts` → `SetBalances` → `InsertTransaction`），同一科目的 id 顺序就是真实记账顺序；created_at 是事务开始时刻，早开事务、晚拿锁的那笔会排到前面，算出没出现过、甚至为负的变动后余额（PG 用例 `TestUserBalanceEntriesEarlyTxLateLock` 造了这种情形）。按 id 排，每行变动后余额都是科目真实出现过的值、不会为负（用户科目有非负约束），最新一行等于科目余额；前提是系统时钟不往回跳。时间列 `at` 仍是交易的 `occurred_at`（事务开始时刻），极少数并发的行会出现上面那行的时间比下面早，跨秒（用户端按分钟显示时跨分钟）才看得出来，属预期，不改。变动后余额：`repo.BalanceEntries` 只在 `ledger_entries` 上用窗口函数算开户以来到这条为止的贷方、借方合计与总数（SQL 只聚合），分页后只给当前页连交易表；service `runningBalance` 相减。代价是每次把这个用户该科目的全部分录排一遍（过滤走 `ledger_entries_account_idx`，排序不走索引），History 同样，后台只读、单人量级可以接受。`order_id` 只在交易来源是订单（`SourceOrder`）时给。只读 ledger 自己的表，不补用户邮箱、订单号（前端从用户详情取）。改记账写路径时守住「先锁科目、再插分录、分录 id 用库默认 uuidv7」，否则这两个读接口的顺序与变动后余额都会错。
  - 账本科目按 id 升序加锁（见 `module-order.md`「科目怎么加锁」）。`Post` 拒收专用 kind（`KindBalanceHold`, `KindBalanceRelease`, `KindOrderPaid`, `KindBalanceAdjusted` 须调专用方法）。
