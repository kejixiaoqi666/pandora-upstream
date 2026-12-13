---
globs:
  - "panel/internal/module/order/service/reseller*.go"
  - "panel/internal/module/order/repo/reseller*.go"
---

# 订单模块：分销销毁

礼品卡退款 `RefundResellerGiftCard`（`reseller_gift_card.go`）只退没取出过的卡、按开卡价原数退（即下面「待激活」那种），规则在 `module-reseller-gift.md`。

- 分销销毁（`DestroyReseller`，退款算法 `resellerDestroyRefund`）：同一事务里先锁订阅、按销毁前的剩余价值算钱，再停订阅、记 `reseller_refund`（借 平台收入 / 贷 用户余额，来源是订阅，同一份只退一次）。退多少：
  - 待激活（客户还没拉过）：原数退回这一份本周期付过的钱，不按时间折；
  - 永久且不限流量的一次性套餐（`resellerFlatRefund`；按比例折时时间比与流量比都恒为 1，用了多久都全额退）：激活后 7 天内全额退，到 7 天整及以后不退（用户 11-30 定，`resellerFlatRefundWindow`）；激活时刻取周期起点（第一次拉取时周期整体平移到那一刻）；
  - 其余（含永久但限流量、不限流量但有天数）：与换套餐同一份折算（`prorationCredit`，剩余时间与剩余流量取少）。永久限流量的按剩余流量比折，用光就退 0，不能靠 7 天全额退反复刷。
  - 用例 `TestResellerDestroyRefund`、`TestResellerDestroyOneTimeFlatWindow`（注入时钟：永久不限流量的第 3 天、7 天内、正好 7 天、刚过 7 天、待激活；永久限流量用光、没用；不限流量有天数；限流量有天数）。销毁不看分销总开关 `reseller.enabled`。
- 销毁前的预估（`PreviewResellerDestroy`，用户端 `GET /v1/me/reseller/subscriptions/:id/destroy-preview`）：分销中心的销毁按钮与确认弹窗要写明按哪种规则退、预计退多少（用户 11-30 定）。只读、不加锁；归属与拦截同销毁（只给 active 的分销商、只看自己名下的分销订阅，别人的回 NotFound，已销毁过的回「已经终止过了」，挂着未完成的续费或变更单回 `ErrOpenChange`，预估不给一个退不了的金额）。返回 `rule`（`flat_window` = 激活后 7 天内全退、之后不退；`prorated` = 按用量折算）、`refund`（整数分，与销毁同一个 `resellerDestroyRefund`，不另算）、`activation_pending`（客户还没用过，原数退回）、`window_remaining_seconds`（只有 `flat_window` 有，handler 向上取整到秒：大于 0 就还能全额退，不会出现「剩 0 秒却全额退」；过了 7 天是 0，待激活是整 7 天；`prorated` 为 null）。页面文案：`flat_window` 写「激活后 7 天内全退，之后不退」并显示剩余天数，`prorated` 写「按用量折算」。用例在 `TestResellerDestroyOneTimeFlatWindow` 里每种先预估再销毁，核对预估等于实退；`TestResellerDestroyPreviewOpenChange`（未完成的单）、reseller handler 的 `TestDestroyPreviewWindowSecondsRoundUp`（取整）。
