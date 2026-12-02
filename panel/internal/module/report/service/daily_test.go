package service

import (
	"context"
	"testing"
	"time"

	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	supportsvc "github.com/aegispanel/aegis/internal/module/support/service"
)

// 站点时间不到 9 点什么都不做（testNow 02:30 UTC，站点时区改成 UTC）。
func TestRunDailyReportBeforeNine(t *testing.T) {
	e := newTestEnv()
	e.ports.tz = "UTC"
	e.ports.dailyOn = true
	if err := e.svc.RunDailyReport(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.ports.daily) != 0 {
		t.Fatalf("不到 9 点不该写日报：%+v", e.ports.daily)
	}
}

// 开关关着不算统计：统计端口报错也不受影响。
func TestRunDailyReportDisabledSkipsStats(t *testing.T) {
	e := newTestEnv()
	e.ports.errFor["SalesBreakdown"] = errBoom
	if err := e.svc.RunDailyReport(context.Background()); err != nil {
		t.Fatalf("开关关着不该去读统计：%v", err)
	}
	if len(e.ports.daily) != 0 {
		t.Fatalf("开关关着不该写日报")
	}
}

// 站点时区 Asia/Shanghai 下 10:30：写昨日（03-09 站点零点）日报，订单收入是各类型之和。
func TestRunDailyReportSends(t *testing.T) {
	e := newTestEnv()
	e.ports.dailyOn = true
	e.ports.sales = ordersvc.SalesBreakdown{Kinds: []ordersvc.KindSales{
		{Kind: "new", Amount: dec("30"), Orders: 2},
		{Kind: "renewal", Amount: dec("50"), Orders: 4},
		{Kind: "upgrade", Amount: dec("10"), Orders: 1},
	}}
	e.ports.topup = ordersvc.KindSales{Kind: "topup", Amount: dec("15"), Orders: 3}
	e.ports.ticketsNew = 6
	e.ports.tickets = supportsvc.OpenTicketStats{Count: 2}
	e.ports.nodeCounts = nodesvc.ReportNodeCounts{Online: 9, Total: 10}

	if err := e.svc.RunDailyReport(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.ports.daily) != 1 {
		t.Fatalf("应写 1 条日报，实际 %d", len(e.ports.daily))
	}
	r := e.ports.daily[0]
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if want := time.Date(2026, 3, 9, 0, 0, 0, 0, loc); !r.Date.Equal(want) {
		t.Fatalf("日期 %v，应为 %v", r.Date, want)
	}
	d := r.Day
	if !d.OrderRevenue.Equal(dec("90")) || !d.TopupRevenue.Equal(dec("15")) ||
		d.NewOrders != 2 || d.RenewOrders != 4 || d.TicketsNew != 6 || d.Signups != 0 {
		t.Fatalf("昨日数字 %+v", d)
	}
	if r.TicketsOpen != 2 || r.NodesOnline != 9 || r.NodesTotal != 10 {
		t.Fatalf("快照 %+v", r)
	}
}
