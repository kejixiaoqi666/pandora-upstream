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

// 估算取在售档里每天最便宜的一档（已归档的档不看），本期价钱 = 本期总时长 × 日价，向下取整到分。
func TestEstimateImportedBasisPicksCheapestDailyActiveTier(t *testing.T) {
	start := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	b := prorationBasis{PeriodStart: start, PeriodEnd: start.Add(357 * day)}
	prices := []catalogsvc.Price{
		estPrice("10.00", "month", 1, catalogsvc.PriceActive),
		estPrice("96.00", "year", 1, catalogsvc.PriceActive),
		estPrice("252.00", "year", 3, catalogsvc.PriceActive), // 252 / 1096 天（含 2028-02-29）= 每天最便宜
		estPrice("1.00", "month", 1, "archived"),              // 已归档的不看
	}
	got := estimateImportedBasis(b, prices)
	if !got.Estimated {
		t.Fatal("该标成估算")
	}
	mustEq(t, "估出的本期价钱", got.Value, dec("82.08")) // 25200 × 357 / 1096 = 8208.39，向下取整
	if got.PaidSpan != 357*day {
		t.Fatalf("PaidSpan = %s，期望本期总时长", got.PaidSpan)
	}
}

// 没有在售档（或本期没有时长）时原样返回，不估。
func TestEstimateImportedBasisNoUsablePrice(t *testing.T) {
	start := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	b := prorationBasis{PeriodStart: start, PeriodEnd: start.Add(30 * day)}
	if got := estimateImportedBasis(b, []catalogsvc.Price{estPrice("10.00", "month", 1, "archived")}); got.Estimated {
		t.Fatal("没有在售档不该估")
	}
	if got := estimateImportedBasis(prorationBasis{PeriodStart: start, PeriodEnd: start}, []catalogsvc.Price{estPrice("10.00", "month", 1, catalogsvc.PriceActive)}); got.Estimated {
		t.Fatal("本期没有时长不该估")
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
