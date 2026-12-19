package service

import (
	"context"
	"errors"
	"testing"
	"time"

	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func TestPaidCycleLabel(t *testing.T) {
	cases := []struct {
		interval string
		count    int
		want     string
	}{
		{"month", 1, "月付"}, {"month", 3, "季付"}, {"month", 6, "半年付"}, {"month", 12, "年付"},
		{"month", 2, "2 个月"}, {"year", 1, "年付"}, {"year", 2, "2 年"}, {"one_time", 1, "一次性"}, {"", 0, "—"},
	}
	for _, c := range cases {
		if got := paidCycleLabel(c.interval, c.count); got != c.want {
			t.Errorf("paidCycleLabel(%q,%d)=%q，期望 %q", c.interval, c.count, got, c.want)
		}
	}
}

func TestPaidChannelAndBreakdown(t *testing.T) {
	d := func(s string) decimal.Decimal { return decimal.RequireFromString(s) }
	p := ordersvc.PaidNotice{ProviderName: "奈何桥支付", Method: "alipay", Subtotal: d("30"), Discount: d("10"), Payable: d("20")}
	if got := paidChannel(p); got != "奈何桥支付 · 支付宝" {
		t.Errorf("渠道=%q", got)
	}
	if got := paidBreakdown(p); got != "原价 30.00，优惠 −10.00，渠道实付 20.00" {
		t.Errorf("明细=%q", got)
	}
	if got := paidChannel(ordersvc.PaidNotice{BalanceApplied: d("5")}); got != "余额支付" {
		t.Errorf("余额付满的渠道=%q", got)
	}
	if got := paidChannel(ordersvc.PaidNotice{ProviderName: "线下", Method: "offline"}); got != "线下" {
		t.Errorf("线下只写渠道名，实际 %q", got)
	}
	if got := paidBreakdown(ordersvc.PaidNotice{}); got != "—" {
		t.Errorf("全零明细=%q", got)
	}
}

func TestPaidVarsSoftFailure(t *testing.T) {
	// 上下文全读不到时，变量写「—」，必有的变量照给
	uid := uuid.New()
	p := ordersvc.PaidNotice{UserID: uid, OrderNo: "N1", Kind: ordersvc.KindRenewal, Total: decimal.RequireFromString("20")}
	v := paidVars(p, "套餐A", "", paidContext{}, time.UTC)
	for _, k := range []string{"email", "traffic", "expires_at", "balance", "registered_at", "paid_at", "channel", "channel_no", "cycle",
		"source", "coupon", "inviter", "today_revenue"} {
		if v[k] != "—" {
			t.Errorf("%s 应为「—」，实际 %q", k, v[k])
		}
	}
	if v["amount"] != "20.00 元" || v["kind"] != "续费" || v["order_no"] != "N1" || v["plan"] != "套餐A" {
		t.Errorf("基础变量不对：%v", v)
	}
}

func TestPaidSourceLabel(t *testing.T) {
	cases := []struct{ source, detail, want string }{
		{ordersvc.SourceWeb, "shop.example.com", "网页 · shop.example.com"},
		{ordersvc.SourceClient, "Clash Verge", "客户端 · Clash Verge"},
		{ordersvc.SourceAPI, "", "接口"},
		{ordersvc.SourceAdmin, "", "后台"},
		{ordersvc.SourceReseller, "r.example.com", "分销 · r.example.com"},
		{ordersvc.SourceUnknown, "", "—"},
	}
	for _, c := range cases {
		if got := paidSourceLabel(c.source, c.detail); got != c.want {
			t.Errorf("paidSourceLabel(%q,%q)=%q，期望 %q", c.source, c.detail, got, c.want)
		}
	}
}

// 邀请人邮箱打码后才进管理员群组（xiaobai 12-19 定）；买家本人的邮箱照旧给完整的。
func TestPaidVarsExtras(t *testing.T) {
	buyer, other, oid := uuid.New(), uuid.New(), uuid.New()
	p := ordersvc.PaidNotice{OrderID: oid, UserID: buyer, Source: ordersvc.SourceClient, SourceDetail: "Clash Verge", CouponCode: "SPRING"}
	pc := paidContext{
		inviters: map[uuid.UUID]string{buyer: "boss@example.com"},
		days:     map[uuid.UUID]dayStat{oid: {count: 3, total: decimal.RequireFromString("59.8")}},
	}
	v := paidVars(p, "套餐A", "buyer@example.com", pc, time.UTC)
	want := map[string]string{
		"email": "buyer@example.com", "source": "客户端 · Clash Verge", "coupon": "SPRING",
		"inviter": "bo***@example.com", "today_revenue": "第 3 单，累计 59.80 元",
	}
	for k, w := range want {
		if v[k] != w {
			t.Errorf("%s=%q，期望 %q", k, v[k], w)
		}
	}
	// 没有邀请人、这单不在当日累计里：写「—」，不写打码的「***」
	v = paidVars(ordersvc.PaidNotice{OrderID: uuid.New(), UserID: other}, "", "", pc, time.UTC)
	if v["inviter"] != "—" || v["today_revenue"] != "—" {
		t.Errorf("缺项应为「—」：inviter=%q today=%q", v["inviter"], v["today_revenue"])
	}
}

type fakeDayRevenue struct {
	rows       []ordersvc.FulfilledAmount
	err        error
	from, toAt time.Time
	toID       uuid.UUID
}

func (f *fakeDayRevenue) FulfilledRetailUpTo(_ context.Context, from, toAt time.Time, toID uuid.UUID, _ int) ([]ordersvc.FulfilledAmount, error) {
	f.from, f.toAt, f.toID = from, toAt, toID
	return f.rows, f.err
}

// 按站点时区分天累计：跨零点重新从 1 数；读的区间从这一页最早那单当天零点到最后一单（含 id 上界）。
func TestLoadDayStatsPerSiteDay(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	d := decimal.RequireFromString
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	t1 := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)  // 站点 12-18 23:00
	t2 := time.Date(2026, 12, 18, 15, 30, 0, 0, time.UTC) // 站点 12-18 23:30
	t3 := time.Date(2026, 12, 18, 16, 10, 0, 0, time.UTC) // 站点 12-19 00:10
	f := &fakeDayRevenue{rows: []ordersvc.FulfilledAmount{{OrderID: a, FulfilledAt: t1, Total: d("10")}, {OrderID: b, FulfilledAt: t2, Total: d("20.5")}, {OrderID: c, FulfilledAt: t3, Total: d("5")}}}
	s := &Service{dayRevenue: f}
	paid := []ordersvc.PaidNotice{{OrderID: b, FulfilledAt: t2}, {OrderID: c, FulfilledAt: t3}}
	got := s.loadDayStats(context.Background(), paid, loc)
	if want := time.Date(2026, 12, 18, 0, 0, 0, 0, loc); !f.from.Equal(want) || !f.toAt.Equal(t3) || f.toID != c {
		t.Fatalf("读的区间 [%v, (%v, %s)]，期望从 %v 到最后一单", f.from, f.toAt, f.toID, want)
	}
	if got[b].count != 2 || !got[b].total.Equal(d("30.5")) {
		t.Errorf("b=%+v，期望当天第 2 单、累计 30.50", got[b])
	}
	if got[c].count != 1 || !got[c].total.Equal(d("5")) {
		t.Errorf("c=%+v，期望次日第 1 单、累计 5", got[c])
	}
	// 超过上限、读失败：不给数
	f.rows = make([]ordersvc.FulfilledAmount, dayStatsLimit+1)
	if got := s.loadDayStats(context.Background(), paid, loc); got != nil {
		t.Errorf("超过上限应不给数，实际 %d 项", len(got))
	}
	f.rows, f.err = nil, errors.New("boom")
	if got := s.loadDayStats(context.Background(), paid, loc); got != nil {
		t.Errorf("读失败应不给数，实际 %d 项", len(got))
	}
}
