package ipintel

import "fmt"

// Floor 是一张新表最低要达到的规模：低于它说明拿到的是残缺数据，不管旧表是什么样都不能用。
type Floor struct {
	Rows4 int
	Rows6 int
	ASNs  int
}

// DefaultFloor 约为 2026-10 实测规模（v4 54 万、v6 18 万、ASN 7.9 万）的四分之一。
var DefaultFloor = Floor{Rows4: 100_000, Rows6: 30_000, ASNs: 20_000}

// MaxShrink 是相对旧表允许的最大缩水比例；超过就保留旧表并告警（与 SubSieve 云 IP 库同一做法）。
const MaxShrink = 0.30

// CheckReplace 判断能否用 next 替换 prev：先看绝对下限，再看相对旧表的缩水。prev 为空（第一次）只看下限。
// 缩水只看「行数」与「v4 覆盖地址数」两项：任何一项掉超过 30% 都算异常。增长不限制。
func CheckReplace(prev, next Stats, floor Floor) error {
	if next.Rows4 < floor.Rows4 || next.Rows6 < floor.Rows6 || next.ASNs < floor.ASNs {
		return fmt.Errorf("%w: 新数据规模过小 v4=%d v6=%d asn=%d（下限 %d/%d/%d）",
			ErrBadData, next.Rows4, next.Rows6, next.ASNs, floor.Rows4, floor.Rows6, floor.ASNs)
	}
	if prev.Rows4+prev.Rows6 == 0 {
		return nil
	}
	if shrunk(prev.Rows4, next.Rows4) || shrunk(prev.Rows6, next.Rows6) || shrunkU(prev.Addrs4, next.Addrs4) {
		return fmt.Errorf("%w: 相对旧数据缩水超过 %.0f%%（v4 %d→%d，v6 %d→%d，v4 地址 %d→%d）",
			ErrBadData, MaxShrink*100, prev.Rows4, next.Rows4, prev.Rows6, next.Rows6, prev.Addrs4, next.Addrs4)
	}
	return nil
}

func shrunk(prev, next int) bool {
	return prev > 0 && float64(next) < float64(prev)*(1-MaxShrink)
}

func shrunkU(prev, next uint64) bool {
	return prev > 0 && float64(next) < float64(prev)*(1-MaxShrink)
}
