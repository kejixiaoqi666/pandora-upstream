---
globs:
  - "panel/internal/module/subscription/**"
---

# 订阅模块（状态、交付、拉取、续费）

计费部分（续费、叠加、换套餐、配额、送流量、重置、节点授权）的改动先逐条对照 `money-checklist.md`（动钱代码自查清单）。

这份只放全模块共用的状态口径、锁序总则与数据巡检。其余按子领域放在下面几份，改到对应代码时自动加载；要用到某一节而它没加载时，直接打开那份。

| 文件 | 管什么（原来这份里的哪几节） |
|---|---|
| `module-subscription-serving.md` | 谁能连、能拉哪些线（与 node 分工） |
| `module-subscription-pull.md` | 订阅拉取（令牌、限流、旧版地址、溯源读、分流组、附加设置、导入页） |
| `module-subscription-domains.md` | 订阅域名分组（选组、分数、探测、防操纵） |
| `module-subscription-links.md` | 链接、换链、备注 |
| `module-subscription-renewal.md` | 到期与续费窗口（续费、叠加、换套餐、延期、开通、试用、终止、后台直接改）、后台换套餐与彻底删除的持有 |
| `module-subscription-quota.md` | 送流量、流量重置、配额滚动 |
| `module-subscription-node-grants.md` | 独立节点授权绑订阅与改放（原「锁序」里的那几条）、删节点时的授权 |
| `module-subscription-grant-traffic.md` | 独立节点单独计流量（00183） |

## 状态口径（全仓库只认这里）
- 库里 `status` 只有 `active` / `expired`（`service/types.go`）；产品上的「能不能续费、叠加、换套餐」用 `StateAt` → `StateLive` / `StateRevivable` / `StateEnded`，关窗只看 `renewal_closed_at`（`service/state.go`）
- `State.AcceptsChange()` 是可续费、可叠加、可变更的唯一判定（`Renew`、`Stack`、`Extend`、`ChangePlan`、order 侧下单前都应对齐）
- 「当前订阅」：`SummariesByUsers` / `ByUser` 里 `currentIndex`（生效优先 → 到期晚 → 创建晚）（`service/read.go`、`service/state.go`）；后台别另写一套
- `status` 转换表只在 `CanTransition`（`active↔expired`）；关窗只写 `renewal_closed_at`、不经 `transition`（`service/state.go` 注释）

## 锁序
- 给 order/giftcard 的写方法在 `s.tx.Do` 内自己 `lockOwned`（FOR NO KEY UPDATE）；调用方先锁订单再调 subscription（`service/service.go` 包注释）
- 用户行与订阅行同在一个事务里时，一律先用户行、后订阅行：identity 先 `LockUser`（FOR NO KEY UPDATE）再调 `CloseUserSubscriptions`（注销）、`GrantSignupTrial`（注册）；subscription 自己从不显式锁 users 行（后台写入口经 `IsDeleted` 加的共享锁也排在锁订阅行之前），同一用户的多份订阅按 id 升序 `lockOwned`（`close.go`）。

## 数据巡检
- `service/integrity.go` / `repo/integrity.go`：`CheckExpireOverdue`（到期早于 now − `IntegrityGrace`（10 分钟）仍 active，走 `subscriptions_active_end_idx`）与 `CheckCloseOverdue`（expired、`renewal_closed_at` 为空、到期早于 now − `RenewalWindow` − 宽限，走 `subscriptions_expired_open_idx`），由 report:integrity 每 30 分钟调（规则见 `module-report-audit.md`「数据巡检」）。改到期扫描 `subscription:expire` 的节奏或单轮上限时，同步宽限与运维手册第 16 章。
