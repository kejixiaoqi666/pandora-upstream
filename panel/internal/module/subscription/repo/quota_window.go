package repo

import "time"

// TrafficQuotaGrace 是「周期已结束、还没滚动」的流量配额行仍算数的时长。
// 配额滚动每 10 分钟一次（被锁跳过时顺延），一天足够覆盖。
// 名单资格、拉取展示与扣量都按同一个窗口取「本期的配额行」，口径只在这里。
const TrafficQuotaGrace = 24 * time.Hour

// trafficQuotaWindowCond 是「本期流量配额行」的条件，别名 qb，两个参数依次为 now、now - TrafficQuotaGrace。
const trafficQuotaWindowCond = `qb.metric = 'traffic.bytes' AND qb.period_start <= ? AND (qb.period_end IS NULL OR qb.period_end > ?)`

// trafficQuotaWindow 返回 trafficQuotaWindowCond 的两个参数。
func trafficQuotaWindow(now time.Time) (time.Time, time.Time) {
	return now, now.Add(-TrafficQuotaGrace)
}

// trafficQuotaSubCond 是「这份订阅此刻算数的流量配额行」，别名 qb，订阅别名 s；三个参数见 trafficQuotaSubArgs。
// 生效中的订阅与 trafficQuotaWindowCond 相同；不在生效期（过期或停用）的订阅算它已开始的每一行：过期后配额不再滚动
// （quota_roll.go 只滚生效中的），每种周期只有一行（quota_balances_sub_metric_period_key），这一行就是最后一期，冻住、不再重置。
// 只靠独立节点授权保活的订阅按它扣量、按它判用尽（用户 12-01 定：用完就停，与普通订阅一样）。
// 名单资格（serving.go）、扣量（charge.go）、拉取展示（credentials.go）用它，口径只在这里。
const trafficQuotaSubCond = `qb.metric = 'traffic.bytes' AND qb.period_start <= ?
	AND (qb.period_end IS NULL OR qb.period_end > ? OR NOT (s.status = 'active' AND s.current_period_end > ?))`

// trafficQuotaSubArgs 返回 trafficQuotaSubCond 的三个参数：now、now - TrafficQuotaGrace、now。
func trafficQuotaSubArgs(now time.Time) []any {
	return []any{now, now.Add(-TrafficQuotaGrace), now}
}
