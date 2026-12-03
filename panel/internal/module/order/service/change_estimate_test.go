package service

import (
	"math/big"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

func estPrice(amount string, interval string, count int, status string) catalogsvc.Price {
	return catalogsvc.Price{UnitAmount: decimal.RequireFromString(amount), BillingInterval: interval, IntervalCount: count, Status: status}
}

// 没有实付记录时的一期价：取与价格快照同档的在售价（已归档的同档不算）；没有同档的取在售里单价最低的一档；没有在售正价不估。
func TestOnePeriodPrice(t *testing.T) {
	prices := []catalogsvc.Price{
		estPrice("1.00", "month", 3, "archived"), // 已归档的同档不看
		estPrice("96.00", "year", 1, catalogsvc.PriceActive),
		estPrice("30.00", "month", 3, catalogsvc.PriceActive),
		estPrice("12.00", "month", 1, catalogsvc.PriceActive),
	}
	if got, ok := onePeriodPrice(prices, "month", 3); !ok || !got.Equal(dec("30.00")) {
		t.Fatalf("同档 = %s %v，期望 30.00", got, ok)
	}
	if got, ok := onePeriodPrice(prices, "month", 6); !ok || !got.Equal(dec("12.00")) {
		t.Fatalf("没有同档取单价最低 = %s %v，期望 12.00", got, ok)
	}
	if _, ok := onePeriodPrice([]catalogsvc.Price{estPrice("10.00", "month", 1, "archived")}, "month", 1); ok {
		t.Fatal("没有在售档不该估")
	}
}

// 本期没有时长或价钱不为正时不估；估了的本期整段当付费时长。
func TestImportedPaidBasis(t *testing.T) {
	start := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	b := prorationBasis{PeriodStart: start, PeriodEnd: start.AddDate(100, 0, 0)}
	got := importedPaidBasis(b, dec("20.00"), 1, false)
	if !got.Estimated || got.LegacyPaid || !got.Value.Equal(dec("20.00")) || got.PaidSpan != b.PeriodEnd.Sub(start) {
		t.Fatalf("一期价基数不对：%+v", got)
	}
	if got := importedPaidBasis(prorationBasis{PeriodStart: start, PeriodEnd: start}, dec("20.00"), 1, false); got.Estimated {
		t.Fatal("本期没有时长不该估")
	}
	if got := importedPaidBasis(b, decimal.Zero, 1, true); got.Estimated || !got.LegacyPaid || !got.Value.IsZero() {
		t.Fatalf("留档实付为 0 不该估，只标出取自留档：%+v", got)
	}
}

// 超出新价的部分按新价档的整天数折成天数：向下取整，最多一整档；一次性价（没有档）与缺档位信息的不折。
func TestEstimatedExtendDays(t *testing.T) {
	now := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	est := func(excess, unit string, interval string, count int) int {
		return estimatedExtendDays(dec(excess), dec(unit), interval, count, now)
	}
	// 年付 96 元（365 天）：多出 24 元 = 91 天（24×365/96 = 91.25，向下取整）
	if got := est("24", "96", "year", 1); got != 91 {
		t.Fatalf("多出 24 元 = %d 天，期望 91", got)
	}
	// 多出的超过一整档：最多一整档（365 天）
	if got := est("500", "96", "year", 1); got != 365 {
		t.Fatalf("封顶一整档 = %d 天，期望 365", got)
	}
	if got := est("5", "10", "one_time", 1); got != 0 {
		t.Fatalf("一次性价不折，实际 %d", got)
	}
	if got := est("5", "10", "", 0); got != 0 {
		t.Fatalf("缺档位信息不折，实际 %d", got)
	}
	if got := est("0", "10", "month", 1); got != 0 {
		t.Fatalf("没有多出不折，实际 %d", got)
	}
}

// 估算的抵扣最多抵到新价（优惠后），只抵不退；非估算的不动。
func TestCapEstimatedCredit(t *testing.T) {
	est := prorationBasis{Estimated: true}
	mustEq(t, "封顶在新价", capEstimatedCredit(est, dec("30"), dec("10"), decimal.Zero), dec("10"))
	mustEq(t, "优惠后封顶", capEstimatedCredit(est, dec("30"), dec("10"), dec("4")), dec("6"))
	mustEq(t, "没到顶不动", capEstimatedCredit(est, dec("3"), dec("10"), decimal.Zero), dec("3"))
	mustEq(t, "非估算不动", capEstimatedCredit(prorationBasis{}, dec("30"), dec("10"), decimal.Zero), dec("30"))
}

// capIs 断言上限 num ÷ den 恰好等于 want（"38.00"、"200/12" 这类有理数，分数的分子分母写整数；不截分）。
func capIs(t *testing.T, name string, p legacyPaid, prices []catalogsvc.Price, want string) {
	t.Helper()
	num, den, ok := p.cap(prices)
	got := new(big.Rat).SetFrac(num.Shift(2).BigInt(), big.NewInt(100*den))
	w, valid := new(big.Rat).SetString(want)
	if !valid {
		t.Fatalf("%s：期望值 %q 写错了", name, want)
	}
	if !ok || got.Cmp(w) != 0 {
		t.Errorf("%s：上限 %s ÷ %d（%v），期望 %s", name, num, den, ok, want)
	}
}

// 升级单 period 换价格档（迁移 00098 的六种，legacyPeriodTiers）：每档价钱各不相同，换错档、漏一档都会取到别的价。
// 那一档不在售时取 min(按月折算, 同一档最近一次的价)：按月折算是在售各档「整档价 ÷ 月数」取最低、乘升级单那一档的月数，
// 不截分；onetime、reset_traffic 没有月数，取在售各档里最便宜的整档价。上限都减升级单的优惠、不低于 0。
func TestLegacyPaidCapPeriodTier(t *testing.T) {
	prices := []catalogsvc.Price{
		estPrice("20.00", "month", 1, catalogsvc.PriceActive),
		estPrice("50.00", "month", 3, catalogsvc.PriceActive),
		estPrice("90.00", "month", 6, catalogsvc.PriceActive),
		estPrice("150.00", "year", 1, catalogsvc.PriceActive),
		estPrice("280.00", "year", 2, catalogsvc.PriceActive),
		estPrice("400.00", "year", 3, catalogsvc.PriceActive),
		estPrice("5.00", "month", 1, "archived"), // 同档在售时不看下架的
	}
	for _, tc := range []struct {
		period, discount, want string
	}{
		{"monthly", "0", "20"},
		{"quarterly", "0", "50"},
		{"half_yearly", "0", "90"},
		{"yearly", "0", "150"},
		{"two_yearly", "0", "280"},
		{"three_yearly", "0", "400"},
		{"onetime", "0", "20"},
		{"reset_traffic", "0", "20"},
		{"quarterly", "12.00", "38"},
		{"monthly", "30.00", "0"},
	} {
		capIs(t, tc.period+" 优惠 "+tc.discount, legacyPaid{Period: tc.period, Discount: dec(tc.discount)}, prices, tc.want)
	}
	// 那一档不在售、也从来没有过价：按月折算，整档价最便宜的不一定月价最低（第四轮补审 E1，第 95 项补定）。
	// sparse 在售季档 45（每月 15）、年档 120（每月 10），最便宜整档是 45，月价最低的是年档。
	sparse := []catalogsvc.Price{
		estPrice("45.00", "month", 3, catalogsvc.PriceActive),
		estPrice("120.00", "year", 1, catalogsvc.PriceActive),
	}
	onlyYear200 := []catalogsvc.Price{estPrice("200.00", "year", 1, catalogsvc.PriceActive)}
	// 同一档下过几次架：取最近建的那个（不按价钱大小挑）。月档在售 20（一年按月折 240）。
	at := func(p catalogsvc.Price, d int) catalogsvc.Price {
		p.CreatedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, d)
		return p
	}
	month20 := estPrice("20.00", "month", 1, catalogsvc.PriceActive)
	withID := func(p catalogsvc.Price, last byte) catalogsvc.Price {
		p.ID[15] = last
		return p
	}
	newer210 := []catalogsvc.Price{month20, at(estPrice("210.00", "year", 1, "archived"), 30), at(estPrice("180.00", "year", 1, "archived"), 1)}
	newer260 := []catalogsvc.Price{month20, at(estPrice("180.00", "year", 1, "archived"), 1), at(estPrice("260.00", "year", 1, "archived"), 30)}
	newer190 := []catalogsvc.Price{month20, at(estPrice("230.00", "year", 1, "archived"), 1), at(estPrice("190.00", "year", 1, "archived"), 30)}
	for _, tc := range []struct {
		name             string
		prices           []catalogsvc.Price
		period, discount string
		want             string
	}{
		{"月付：10 × 1", sparse, "monthly", "0", "10"},
		{"半年付：10 × 6", sparse, "half_yearly", "0", "60"},
		{"两年付：10 × 24", sparse, "two_yearly", "0", "240"},
		{"三年付：10 × 36", sparse, "three_yearly", "0", "360"},
		{"季档在售就用季档，不折", sparse, "quarterly", "0", "45"},
		{"年档在售就用年档", sparse, "yearly", "0", "120"},
		{"折出来的减优惠", sparse, "monthly", "3.00", "7"},
		{"没有月数的 period 取最便宜整档", sparse, "onetime", "0", "45"},
		{"E1：200 ÷ 12，不截分", onlyYear200, "monthly", "0", "200/12"},
		{"季付只剩年档：200 ÷ 12 × 3", onlyYear200, "quarterly", "0", "50"},
		{"只剩年档以上：三年档月价最低，400 ÷ 36 × 3", prices[3:6], "quarterly", "0", "400/12"},
		{"不截分再减优惠：200 ÷ 12 − 0.01", onlyYear200, "monthly", "0.01", "19988/1200"},
		// 第五轮补审：长档原价比按月折算便宜时取原价
		{"年档下架过 200、只剩月档 20：min(240, 200)", []catalogsvc.Price{month20, estPrice("200.00", "year", 1, "archived")}, "yearly", "0", "200"},
		{"年档下架过 300：min(240, 300)", []catalogsvc.Price{month20, estPrice("300.00", "year", 1, "archived")}, "yearly", "0", "240"},
		{"下架过的减优惠：200 − 15", []catalogsvc.Price{month20, estPrice("200.00", "year", 1, "archived")}, "yearly", "15.00", "185"},
		{"下架过几次，最近的是 210：min(240, 210)", newer210, "yearly", "0", "210"},
		{"下架过几次，最近的是 260：min(240, 260)", newer260, "yearly", "0", "240"},
		{"下架过几次，最近的 190 比早先的 230 便宜：min(240, 190)", newer190, "yearly", "0", "190"},
		// 第六轮补审阻塞：最近一次的价是 0 元也算（目录与价格表都允许 0 元），上限 0
		{"最近一次下架是 0 元、更早有过 180", []catalogsvc.Price{month20, at(estPrice("180.00", "year", 1, "archived"), 1), at(estPrice("0", "year", 1, "archived"), 30)}, "yearly", "0", "0"},
		{"同一档从来只有 0 元", []catalogsvc.Price{month20, estPrice("0", "year", 1, "archived")}, "yearly", "0", "0"},
		// created_at 完全相同时按 id 定先后（uuidv7，大的晚建），不看遍历顺序
		{"同一时刻建的两条，id 大的 190 在前", []catalogsvc.Price{month20, withID(estPrice("190.00", "year", 1, "archived"), 2), withID(estPrice("230.00", "year", 1, "archived"), 1)}, "yearly", "0", "190"},
		{"同一时刻建的两条，id 大的 190 在后", []catalogsvc.Price{month20, withID(estPrice("230.00", "year", 1, "archived"), 1), withID(estPrice("190.00", "year", 1, "archived"), 2)}, "yearly", "0", "190"},
		{"别的档下架过不算：季档 10 下架、只剩年档 200", []catalogsvc.Price{estPrice("10.00", "month", 3, "archived"), estPrice("200.00", "year", 1, catalogsvc.PriceActive)}, "monthly", "0", "200/12"},
	} {
		capIs(t, tc.name, legacyPaid{Period: tc.period, Discount: dec(tc.discount)}, tc.prices, tc.want)
	}
	if _, _, ok := (legacyPaid{Period: "monthly"}).cap([]catalogsvc.Price{estPrice("200.00", "year", 1, "archived")}); ok {
		t.Error("没有在售正价时不该有上限（下架过的价不单独算）")
	}
}

// 分销销毁按原数退回（待激活）时同样按 Value ÷ ValueDiv 算、截到分：今天分销订阅的基数 ValueDiv 都是 0 或 1，
// 守住以后把估算基数传进来时不会把 Value 当钱多退（第六轮补审建议）。
func TestResellerDestroyRefundHonorsValueDiv(t *testing.T) {
	b := prorationBasis{Value: dec("200.00"), ValueDiv: 12}
	mustEq(t, "待激活原数退回", resellerDestroyRefund(b, subsvc.Subscription{ActivationPending: true}, time.Now()), dec("16.66"))
}

// 价钱不是整分（迁入订阅按月折算的上限 200 ÷ 12）时，抵扣按比例只截一次分：16.666… × 29/30 = 16.111… → 16.11
// （先截成 16.66 再折是 16.10）；明细的 paid 截到分只给展示。
func TestProrationCreditValueDivTruncatesOnce(t *testing.T) {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	b := importedPaidBasis(prorationBasis{PeriodStart: start, PeriodEnd: start.Add(30 * day)}, dec("200.00"), 12, true)
	credit, d := prorationCredit(b, start.Add(day))
	mustEq(t, "抵扣", credit, dec("16.11"))
	mustEq(t, "明细 paid", d.Paid, dec("16.66"))
}
