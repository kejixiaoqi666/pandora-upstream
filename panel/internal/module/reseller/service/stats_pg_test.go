package service

// 分销中心统计（真库只用到分销商表；订单用替身）。

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func (f *fakeOrders) ResellerDaily(context.Context, uuid.UUID, time.Time, string) ([]ordersvc.ResellerDay, error) {
	return f.days, nil
}

func approvedReseller(t *testing.T, e *env) context.Context {
	t.Helper()
	user, admin := e.newUser(), e.newUser()
	uctx, actx := asUser(e.ctx, user), asAdmin(e.ctx, admin)
	app, err := e.svc.Apply(uctx, ApplyInput{Contact: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Approve(actx, app.ID, ApproveInput{}); err != nil {
		t.Fatal(err)
	}
	return uctx
}

func TestBuildStats(t *testing.T) {
	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	day := func(y int, m time.Month, d, opened, renewed int, spent, refunded int64) ordersvc.ResellerDay {
		return ordersvc.ResellerDay{
			Day: time.Date(y, m, d, 0, 0, 0, 0, time.UTC), Opened: opened, Renewed: renewed,
			Spent: decimal.NewFromInt(spent), Refunded: decimal.NewFromInt(refunded),
		}
	}
	st := buildStats([]ordersvc.ResellerDay{
		day(2026, 1, 3, 5, 0, 50, 0),   // 只进累计
		day(2026, 11, 20, 1, 1, 20, 0), // 近 30 天，不在本月
		day(2026, 12, 1, 2, 0, 16, 8),  // 本月，不在近 7 天
		day(2026, 11, 28, 0, 3, 30, 0), // 近 7 天（跨月），不在本月
		day(2026, 12, 4, 4, 1, 45, 10), // 今天
	}, now)
	check := func(name string, got StatsTotals, opened, renewed int, spent, refunded int64) {
		t.Helper()
		if got.Opened != opened || got.Renewed != renewed || !got.Spent.Equal(decimal.NewFromInt(spent)) || !got.Refunded.Equal(decimal.NewFromInt(refunded)) {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	check("today", st.Today, 4, 1, 45, 10)
	check("week", st.Week, 6, 4, 91, 18)
	check("month", st.Month, 6, 1, 61, 18)
	check("all", st.All, 12, 5, 161, 18)
	if len(st.Days) != StatsDays || st.Days[0].Date != "2026-11-05" || st.Days[StatsDays-1].Date != "2026-12-04" {
		t.Fatalf("days: %d %s..%s", len(st.Days), st.Days[0].Date, st.Days[len(st.Days)-1].Date)
	}
	if st.Days[15].Date != "2026-11-20" || st.Days[15].Opened != 1 || st.Days[14].Opened != 0 {
		t.Fatalf("按天: %+v %+v", st.Days[14], st.Days[15])
	}
}

// 后台看的统计与分销商自己看的是同一份；只给管理员看，不是分销商回 NotFound。
func TestAdminResellerStats(t *testing.T) {
	e := newEnv(t)
	seller, other, admin := e.newUser(), e.newUser(), e.newUser()
	if err := e.svc.repo.UpsertReseller(e.ctx, seller, admin, time.Now(), nil, nil); err != nil {
		t.Fatal(err)
	}
	e.orders.days = []ordersvc.ResellerDay{{Day: time.Now().UTC(), Opened: 3, Renewed: 1, Spent: decimal.NewFromInt(96), Refunded: decimal.NewFromInt(24)}}
	got, err := e.svc.AdminResellerStats(asAdmin(e.ctx, admin), seller)
	if err != nil {
		t.Fatal(err)
	}
	mine, err := e.svc.MyStats(asUser(e.ctx, seller))
	if err != nil {
		t.Fatal(err)
	}
	if got.All.Opened != 3 || got.All.Renewed != 1 || !got.All.Spent.Equal(decimal.NewFromInt(96)) || !reflect.DeepEqual(got, mine) {
		t.Fatalf("后台 %+v，自己 %+v", got.All, mine.All)
	}
	if _, err := e.svc.AdminResellerStats(asAdmin(e.ctx, admin), other); codeOf(err) != errs.NotFound {
		t.Fatalf("不是分销商应 404，got %v", err)
	}
	if _, err := e.svc.AdminResellerStats(asUser(e.ctx, seller), seller); codeOf(err) != errs.Forbidden {
		t.Fatalf("用户端主体应 403，got %v", err)
	}
}

func countAction(actions []string, want string) int {
	n := 0
	for _, a := range actions {
		if a == want {
			n++
		}
	}
	return n
}

func (f *fakeOrders) ResellerTotals(context.Context, []uuid.UUID, time.Time) ([]ordersvc.ResellerTotal, error) {
	return f.totals, nil
}
