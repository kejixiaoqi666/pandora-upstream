package service

import (
	"testing"
	"time"
	_ "time/tzdata" // 抽样的时区不依赖机器上装没装时区库

	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// 节点价的各档（catalog nodePriceTiers 与迁移 00111 的 CHECK）在日历上最短的长度，往回排的段拿它当分母（C2f 第六轮双审阻塞 1）。
// 以后加档要在这里加一行，并重新核对「最短长度 ≤ 真实段长」。
var nodeTierShortest = []struct {
	interval string
	count    int
	want     int64
}{
	{"month", 1, 28}, {"month", 3, 89}, {"month", 6, 181},
	{"year", 1, 365}, {"year", 2, 730}, {"year", 3, 1095},
}

func TestShortestPeriodDays(t *testing.T) {
	for _, c := range nodeTierShortest {
		if got := shortestPeriodDays(subsvc.PriceSnapshot{Interval: c.interval, IntervalCount: c.count}); got != c.want {
			t.Errorf("%s×%d：最短 %d 天，期望 %d", c.interval, c.count, got, c.want)
		}
	}
}

// 真实的段按站点时区从某个时刻起 PeriodEndFor 一整期，有夏令时的时区里段长会差一小时（半小时夏令时差半小时）；按天四舍五入后
// 仍不短于 shortestPeriodDays（它在 UTC 里枚举）。几个时区里每 7 小时取一个起点（各个钟点、各天都会落到），跨好几次切换。
func TestShortestPeriodDaysNotLongerThanRealSpanAcrossDST(t *testing.T) {
	for _, zone := range []string{"America/New_York", "Europe/London", "Australia/Lord_Howe", "America/Santiago"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range nodeTierShortest {
			p := subsvc.PriceSnapshot{Interval: c.interval, IntervalCount: c.count}
			lmin := shortestPeriodDays(p)
			for st := time.Date(2026, 1, 1, 0, 0, 0, 0, loc); st.Year() < 2034; st = st.Add(7 * time.Hour) {
				st := st.In(loc)
				if d := (paidSpan{start: st, end: subsvc.PeriodEndFor(st, p)}).days(); d < lmin {
					t.Fatalf("%s %s×%d：从 %s 起的段 %d 天，短于最短长度 %d", zone, c.interval, c.count, st, d, lmin)
				}
			}
		}
	}
}
