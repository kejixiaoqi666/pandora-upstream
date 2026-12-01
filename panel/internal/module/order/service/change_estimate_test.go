package service

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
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
	got := importedPaidBasis(b, dec("20.00"), false)
	if !got.Estimated || got.LegacyPaid || !got.Value.Equal(dec("20.00")) || got.PaidSpan != b.PeriodEnd.Sub(start) {
		t.Fatalf("一期价基数不对：%+v", got)
	}
	if got := importedPaidBasis(prorationBasis{PeriodStart: start, PeriodEnd: start}, dec("20.00"), false); got.Estimated {
		t.Fatal("本期没有时长不该估")
	}
	if got := importedPaidBasis(b, decimal.Zero, true); got.Estimated || !got.LegacyPaid || !got.Value.IsZero() {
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

// 升级单 period 换价格档（迁移 00098 的六种，legacyPeriodTiers）：每档价钱各不相同，换错档、漏一档都会取到别的价。
// 那一档不在售时按月折算（在售各档「整档价 ÷ 月数」取最低，乘升级单那一档的月数，向下截到分）；onetime、reset_traffic
// 没有月数，退回在售各档里最便宜的整档价。上限都减升级单的优惠、不低于 0。
func TestLegacyPaidCapPeriodTier(t *testing.T) {
	prices := []catalogsvc.Price{
		estPrice("20.00", "month", 1, catalogsvc.PriceActive),
		estPrice("50.00", "month", 3, catalogsvc.PriceActive),
		estPrice("90.00", "month", 6, catalogsvc.PriceActive),
		estPrice("150.00", "year", 1, catalogsvc.PriceActive),
		estPrice("280.00", "year", 2, catalogsvc.PriceActive),
		estPrice("400.00", "year", 3, catalogsvc.PriceActive),
		estPrice("5.00", "month", 1, "archived"), // 已下架的不看
	}
	for _, tc := range []struct {
		period, discount, want string
	}{
		{"monthly", "0", "20.00"},
		{"quarterly", "0", "50.00"},
		{"half_yearly", "0", "90.00"},
		{"yearly", "0", "150.00"},
		{"two_yearly", "0", "280.00"},
		{"three_yearly", "0", "400.00"},
		{"onetime", "0", "20.00"},
		{"reset_traffic", "0", "20.00"},
		{"quarterly", "12.00", "38.00"},
		{"monthly", "30.00", "0"},
	} {
		got, ok := legacyPaid{Period: tc.period, Discount: dec(tc.discount)}.cap(prices)
		if !ok || !got.Equal(dec(tc.want)) {
			t.Errorf("%s 优惠 %s：上限 %s %v，期望 %s", tc.period, tc.discount, got, ok, tc.want)
		}
	}
	// 那一档不在售：按月折算，整档价最便宜的不一定月价最低（第四轮补审 E1，第 95 项补定）。
	// sparse 在售季档 45（每月 15）、年档 120（每月 10），最便宜整档是 45，月价最低的是年档。
	sparse := []catalogsvc.Price{
		estPrice("5.00", "month", 1, "archived"),
		estPrice("45.00", "month", 3, catalogsvc.PriceActive),
		estPrice("120.00", "year", 1, catalogsvc.PriceActive),
	}
	onlyYear200 := []catalogsvc.Price{estPrice("200.00", "year", 1, catalogsvc.PriceActive)}
	for _, tc := range []struct {
		name             string
		prices           []catalogsvc.Price
		period, discount string
		want             string
	}{
		{"月付：10 × 1", sparse, "monthly", "0", "10.00"},
		{"半年付：10 × 6", sparse, "half_yearly", "0", "60.00"},
		{"两年付：10 × 24", sparse, "two_yearly", "0", "240.00"},
		{"三年付：10 × 36", sparse, "three_yearly", "0", "360.00"},
		{"季档在售就用季档，不折", sparse, "quarterly", "0", "45.00"},
		{"年档在售就用年档", sparse, "yearly", "0", "120.00"},
		{"折出来的减优惠", sparse, "monthly", "3.00", "7.00"},
		{"没有月数的 period 取最便宜整档", sparse, "onetime", "0", "45.00"},
		{"E1：200 ÷ 12 向下截到分", onlyYear200, "monthly", "0", "16.66"},
		{"季付只剩年档：200 ÷ 12 × 3", onlyYear200, "quarterly", "0", "50.00"},
		{"只剩年档以上：三年档月价最低", prices[3:], "quarterly", "0", "33.33"},
	} {
		got, ok := legacyPaid{Period: tc.period, Discount: dec(tc.discount)}.cap(tc.prices)
		if !ok || !got.Equal(dec(tc.want)) {
			t.Errorf("%s：上限 %s %v，期望 %s", tc.name, got, ok, tc.want)
		}
	}
	if _, ok := (legacyPaid{Period: "monthly"}).cap(prices[6:]); ok {
		t.Error("没有在售正价时不该有上限")
	}
}
