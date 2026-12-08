---
globs:
  - "panel/internal/module/subscription/service/bonus*.go"
  - "panel/internal/module/subscription/service/reset*.go"
  - "panel/internal/module/subscription/service/resets_used*.go"
  - "panel/internal/module/subscription/service/quota_roll*.go"
  - "panel/internal/module/subscription/service/period*.go"
  - "panel/internal/module/subscription/service/read*.go"
  - "panel/internal/module/subscription/service/customer*.go"
  - "panel/internal/module/subscription/repo/quota*.go"
---

# 订阅模块：送流量、重置与配额滚动

## 送流量
- `GrantBonus`（`service/bonus.go`）：礼品卡、后台「加流量」（`AdminGrantTraffic`，同一事务、审计 `traffic_granted`）、盲盒奖品共用，加到流量配额行的 `bonus_value`（饱和加）：订阅套餐加在本周期 cycle 行（滚动时清零，当期有效），一次性加在 total 行（一直有效）；只许 `StateLive`（否则 `ErrNotActive`），没有限额流量行回 `ErrUnlimited`；不写事件与审计（调用方写），提交后通知名单
- `remaining`（生成列）= `limit_value + bonus_value − consumed`：扣量、名单、拉取总量、流量提醒都按它；换套餐与过期恢复重建配额时清零

## 流量重置
- 付费重置次数 `ResetsUsed`（`service/resets_used.go`）：数 `traffic_reset_logs` 里 reason = order 的不同订单号，订阅套餐从本周期 cycle 行起点、一次性从 total 行起点起数；order 建重置单时与 `Plan.ResetLimit` 比，摘要里也带 `ResetsUsed`、`ResetLimit`、`ResetPrice`
- 后台手动、礼品卡、用户购买共用 `ResetTraffic`（`service/reset.go`）：只清生效中订阅全部流量配额行的已用量，每行一条 `traffic_reset_logs`，提交后通知名单；原因 `manual`（ActorID 必填）、`gift_card`、`order`（`ResetOrder`，UserID 必填校验归属，备注写订单号，由 order 履约流量重置单时调）。`TrafficReset.At` 非零时按它判生效（order 结算传结算时刻），零值用自己的时钟

## 配额滚动
- `RollQuotas`：第一遍后 `QuotaRollsRemain`，有则隔 `rollQuotaRetryDelay` 再滚一遍（`service/quota_roll.go`）
- 滚动清零 `consumed` 与 `bonus_value`；订阅套餐的 cycle 行滚进新周期时把订阅的 `plan_version_id` 切到套餐当前版本（`SwitchPlanVersions`，只改仍是旧版本的行），上限按新版本写；版本里没有这一行的定义就不动上限（一次性套餐遗留的 cycle 行照滚、不切版本）
- 周期起止只在 `period.go` 算，repo 只筛到期行
- 用户端要看得出「下期会变」（用户 10-21 定）：`summaryOf` 给每份算 `Usage`（锁定版本的流量定义、生效设备上限、限速，`usageOf`）与 `NextUsage`（`nextUsageOf`：只有订阅套餐、没停用、`plan.CurrentVersionID` 非空且不是锁定版本、三项里至少一项不同才有，口径同上面滚动切版本；一次性恒为 nil）；目标版本与锁定版本在 `summarize` 里同一次 `VersionsByIDs` 读，不加 SQL。用户端 DTO `usage` / `next_usage`（`service/read.go`、`handler/dto.go`）
