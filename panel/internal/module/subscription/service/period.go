package service

import (
	"math/big"
	"time"
)

// 周期计算只在 Go 里做，不进 SQL。

// ValidInterval 判断计费周期是否合法。
func ValidInterval(interval string) bool {
	switch interval {
	case "day", "week", "month", "quarter", "year", "one_time":
		return true
	}
	return false
}

// AddInterval 按计费周期推进时间。用 AddDate：1 月 31 日 + 1 月 = 3 月 3 日（平年），与多数支付平台一致。
// count<=0 按 1；one_time 加 100 年作远期哨兵；未知周期按月。
func AddInterval(from time.Time, interval string, count int) time.Time {
	if count <= 0 {
		count = 1
	}
	return shiftInterval(from, interval, count)
}

// shiftInterval 按计费周期推进 n 期，n 为负往回推。
func shiftInterval(from time.Time, interval string, n int) time.Time {
	switch interval {
	case "day":
		return from.AddDate(0, 0, n)
	case "week":
		return from.AddDate(0, 0, 7*n)
	case "month":
		return from.AddDate(0, n, 0)
	case "quarter":
		return from.AddDate(0, 3*n, 0)
	case "year":
		return from.AddDate(n, 0, 0)
	case "one_time":
		return from.AddDate(100*n, 0, 0)
	default:
		return from.AddDate(0, n, 0)
	}
}

// PermanentFor 报告这个价格买下的是不是永久：一次性价没有有效天数。永久订阅的期末落在 AddInterval 的远期哨兵（开通时 + 100 年），
// 订阅上用 permanent 列另存这个事实（00139），不再靠「期末离现在超过 50 年」去猜。
func PermanentFor(p PriceSnapshot) bool {
	return p.Interval == "one_time" && (p.ValidityDays == nil || *p.ValidityDays <= 0)
}

// PeriodEndFor 是从 start 开一整期的期末：一次性价有天数时 start + N 天，没有天数（永久）时落远期哨兵；
// 订阅价按计费周期推进。结果截到微秒（与库里 timestamptz 同精度）。
func PeriodEndFor(start time.Time, p PriceSnapshot) time.Time {
	if p.Interval == "one_time" && p.ValidityDays != nil && *p.ValidityDays > 0 {
		return start.AddDate(0, 0, *p.ValidityDays).Truncate(time.Microsecond)
	}
	return AddInterval(start, p.Interval, p.IntervalCount).Truncate(time.Microsecond)
}

// PeriodStartFor 是 PeriodEndFor 的反推：期末为 end 的一整期从哪天起（往回推一期）。月末进位时（1 月 31 日 + 1 月 = 3 月 3 日）
// 反推不回原处，只给估算用。
func PeriodStartFor(end time.Time, p PriceSnapshot) time.Time {
	if p.Interval == "one_time" && p.ValidityDays != nil && *p.ValidityDays > 0 {
		return end.AddDate(0, 0, -*p.ValidityDays).Truncate(time.Microsecond)
	}
	count := p.IntervalCount
	if count <= 0 {
		count = 1
	}
	return shiftInterval(end, p.Interval, -count).Truncate(time.Microsecond)
}

// StackEnd 是一次性套餐叠加后的期末：原来已永久或新价永久 → 永久哨兵（原来已永久保持原期末，否则从 now 起）；
// 否则 max(原期末, now) + N 天。叠加后是否永久见 StackPermanent。
func StackEnd(oldEnd time.Time, oldPermanent bool, now time.Time, p PriceSnapshot) time.Time {
	if oldPermanent || PermanentFor(p) {
		if oldPermanent {
			return oldEnd
		}
		return AddInterval(now, "one_time", 1).Truncate(time.Microsecond)
	}
	base := oldEnd
	if now.After(base) {
		base = now
	}
	return base.AddDate(0, 0, *p.ValidityDays).Truncate(time.Microsecond)
}

// StackPermanent 是叠加之后订阅是不是永久：原来已永久，或叠加的价格永久。
func StackPermanent(oldPermanent bool, p PriceSnapshot) bool {
	return oldPermanent || PermanentFor(p)
}

// CycleLength 是从 from 起一个计费周期的长度。
func CycleLength(from time.Time, interval string, count int) time.Duration {
	return AddInterval(from, interval, count).Sub(from)
}

// QuotaPeriodEnd 算配额行的周期结束：total 无结束（nil），day、month 按自然长度，cycle 跟订阅的计费周期。
func QuotaPeriodEnd(period string, start, cycleEnd time.Time) *time.Time {
	var end time.Time
	switch period {
	case PeriodTotal:
		return nil
	case PeriodDay:
		end = start.AddDate(0, 0, 1)
	case PeriodMonth:
		end = start.AddDate(0, 1, 0)
	default:
		end = cycleEnd
	}
	return &end
}

// RenewalBase 算续费从哪里接：提前续费接旧到期；到期前下单、回调晚到也接旧到期；否则从付款时刻重开（restart）。
func RenewalBase(oldEnd, paidAt time.Time, orderCreatedAt *time.Time) (base time.Time, restart bool) {
	if oldEnd.After(paidAt) {
		return oldEnd, false
	}
	if orderCreatedAt != nil && orderCreatedAt.Before(oldEnd) {
		return oldEnd, false
	}
	return paidAt, true
}

// ExtendBase 算延期基准：没过期接旧到期；已过期（lapsed）从 now 起。
func ExtendBase(oldEnd, now time.Time) (base time.Time, lapsed bool) {
	lapsed = !oldEnd.After(now)
	if lapsed {
		return now, true
	}
	return oldEnd, false
}

// ProratedQuota 按天数折算一个周期的额度：limit × days×24h ÷ cycle，向下取整，整数运算不经浮点；
// 参数非正或结果超出 int64 返回 0。
func ProratedQuota(limit int64, days int, cycle time.Duration) int64 {
	if limit <= 0 || days <= 0 || cycle <= 0 {
		return 0
	}
	n := new(big.Int).Mul(big.NewInt(limit), new(big.Int).Mul(big.NewInt(int64(days)), big.NewInt(int64(24*time.Hour))))
	n.Quo(n, big.NewInt(int64(cycle)))
	if !n.IsInt64() {
		return 0
	}
	return n.Int64()
}

// NextCycleEnd 算 cycle 配额下一期的结束：再推一期会越过订阅到期时，把零头并进这一期、直接到订阅到期。
func NextCycleEnd(start, subEnd time.Time, interval string, count int) time.Time {
	next := AddInterval(start, interval, count)
	if AddInterval(next, interval, count).After(subEnd) {
		return subEnd
	}
	return next
}

// RenewUntil 算用户端「续一期到哪天」：没到期从到期接，否则从 now 起。
func RenewUntil(periodEnd, now time.Time, interval string, count int) time.Time {
	base := now
	if periodEnd.After(now) {
		base = periodEnd
	}
	return AddInterval(base.UTC(), interval, count).Truncate(time.Microsecond)
}
