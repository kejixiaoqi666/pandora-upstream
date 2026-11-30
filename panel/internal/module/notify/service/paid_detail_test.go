package service

import (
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
	for _, k := range []string{"email", "traffic", "expires_at", "balance", "registered_at", "paid_at", "channel", "channel_no", "cycle"} {
		if v[k] != "—" {
			t.Errorf("%s 应为「—」，实际 %q", k, v[k])
		}
	}
	if v["amount"] != "20.00 元" || v["kind"] != "续费" || v["order_no"] != "N1" || v["plan"] != "套餐A" {
		t.Errorf("基础变量不对：%v", v)
	}
}
