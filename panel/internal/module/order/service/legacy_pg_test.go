package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// 迁入的旧系统历史订单（迁入工具已删，表里的数据照旧读）：用户端只看自己的；后台可按邮箱搜；销售拆分与续费估算读得到。
func TestLegacyOrders(t *testing.T) {
	e, ctx := newEnv(t)
	a, b := e.mkUser(t, ctx), e.mkUser(t, ctx)
	paid := time.Now().UTC().Add(-48 * time.Hour)
	mk := func(id int64, user uuid.UUID, kind, status, total string) {
		var paidAt *time.Time
		if status != "cancelled" {
			paidAt = &paid
		}
		e.mustExec(t, ctx, `INSERT INTO legacy_orders (source, source_order_id, trade_no, user_id, kind, status, plan_name, period, total_amount, created_at, paid_at)
			VALUES ('xboard', ?, ?, ?, ?, ?, '年卡', 'yearly', ?, ?, ?)`,
			id, "T"+total+kind+status+user.String()[:4], user, kind, status, total, paid, paidAt)
	}
	mk(1, a, "new", "completed", "10.00")
	mk(2, a, "renewal", "completed", "20.00")
	mk(3, a, "renewal", "cancelled", "99.00")
	mk(4, b, "new", "offset", "5.00")

	mine, err := e.svc.MyLegacyOrders(asUser(ctx, a), LegacyFilter{Limit: 10})
	if err != nil || mine.Total != 3 || len(mine.Orders) != 3 || mine.Orders[0].UserID != uuid.Nil {
		t.Fatalf("用户端 %+v err=%v", mine, err)
	}
	done, err := e.svc.MyLegacyOrders(asUser(ctx, a), LegacyFilter{Statuses: []string{"completed"}, Limit: 10})
	if err != nil || done.Total != 2 {
		t.Fatalf("按状态筛选 %+v err=%v", done, err)
	}
	if _, err := e.svc.MyLegacyOrders(asUser(ctx, a), LegacyFilter{Statuses: []string{"bogus"}}); err == nil {
		t.Fatal("不认识的状态应报错")
	}

	admin := e.mkUser(t, ctx)
	list, err := e.svc.AdminLegacyOrders(asAdmin(ctx, admin), LegacyFilter{Q: e.users.emails[b], Limit: 10})
	if err != nil || list.Total != 1 || list.Orders[0].UserEmail != e.users.emails[b] {
		t.Fatalf("后台按邮箱搜 %+v err=%v", list, err)
	}
	// 用户详情「历史订单」页签：按用户筛，分页的总数是这个人的
	byUser, err := e.svc.AdminLegacyOrders(asAdmin(ctx, admin), LegacyFilter{UserID: &a, Limit: 2})
	if err != nil || byUser.Total != 3 || len(byUser.Orders) != 2 || byUser.Orders[0].UserID != a || byUser.Orders[0].UserEmail != e.users.emails[a] {
		t.Fatalf("后台按用户 %+v err=%v", byUser, err)
	}
	if none, err := e.svc.AdminLegacyOrders(asAdmin(ctx, admin), LegacyFilter{UserID: &admin, Limit: 10}); err != nil || none.Total != 0 || len(none.Orders) != 0 {
		t.Fatalf("没有历史订单的人 %+v err=%v", none, err)
	}

	sb, err := e.svc.SalesBreakdown(ctx, paid.Add(-time.Hour), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	total := decimal.Zero
	for _, k := range sb.Kinds {
		total = total.Add(k.Amount)
	}
	if !total.Equal(decimal.RequireFromString("35.00")) { // 已取消的 99 不算
		t.Fatalf("销售合计 %s", total)
	}

	// 仪表盘估续费额只认总额大于 0 的单（与换套餐取实付不同，那边 0 元单也算最近一笔）：只有 0 元单的 c 不估
	c := e.mkUser(t, ctx)
	mk(5, c, "renewal", "completed", "0.00")
	last, err := e.svc.LegacyLastPaidByUser(ctx, []uuid.UUID{a, b, c})
	if err != nil || !last[a].Equal(decimal.RequireFromString("20.00")) || len(last) != 1 {
		t.Fatalf("最近一笔 %v err=%v", last, err)
	}
}
