package service

import (
	"errors"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// 流量用量、累计付款的筛选与排序：数据在 subscription、order，这里用端口替身给定，核对 identity 自己的部分
// （条件原样传到端口、命中集合的取并取交与取反、排序顺序与没有值的位置、校验）。端口真实现的 SQL 在各自模块的 PG 用例里。
func TestPGListUsersTrafficAndPaidFilters(t *testing.T) {
	_, f, u, list := sortEnv(t)
	a, b, c, d := u[0], u[1], u[2], u[3]
	check := func(name string, fl UserFilter, want ...User) {
		t.Helper()
		rows, total, err := list(fl, UserSort{}, 50, 0)
		if err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		if got := idSet(rows); got != wantSet(want...) || total != int64(len(want)) {
			t.Fatalf("%s：命中 %s（共 %d），期望 %s", name, got, total, wantSet(want...))
		}
	}
	dec := func(s string) *decimal.Decimal { v := decimal.RequireFromString(s); return &v }

	// 流量：命中名单由订阅端口决定，identity 只核对条件原样传过去、名单只保留命中的人
	f.subs.trafficIDs = []uuid.UUID{a.ID, c.ID}
	check("已用流量区间", UserFilter{TrafficUsedMin: ptr(int64(100)), TrafficUsedMax: ptr(int64(900))}, a, c)
	if got := f.subs.lastTraffic; got.UsedMin == nil || *got.UsedMin != 100 || got.UsedMax == nil || *got.UsedMax != 900 || got.PctMin != nil {
		t.Fatalf("订阅端口收到的流量条件不对：%+v", got)
	}
	check("已用比例", UserFilter{TrafficPctMin: ptr(90)}, a, c)
	if got := f.subs.lastTraffic; got.PctMin == nil || *got.PctMin != 90 || got.UsedMin != nil || got.UsedMax != nil {
		t.Fatalf("订阅端口收到的比例条件不对：%+v", got)
	}
	check("流量加余额取交集", UserFilter{TrafficPctMin: ptr(1), BalanceMin: dec("100")}, c)
	f.subs.trafficIDs = nil
	check("流量没有人命中", UserFilter{TrafficUsedMin: ptr(int64(1))})

	// 累计付款：a 100、c 250.50、d 3，b 没有订单（按 0）
	f.orders.stats = map[uuid.UUID]OrderStat{
		a.ID: {Orders: 2, Paid: decimal.RequireFromString("100")},
		c.ID: {Orders: 1, Paid: decimal.RequireFromString("250.50")},
		d.ID: {Orders: 1, Paid: decimal.RequireFromString("3")},
	}
	check("累计付款不少于 10", UserFilter{PaidMin: dec("10")}, a, c)
	check("累计付款不少于 100（含边界）", UserFilter{PaidMin: dec("100.00")}, a, c)
	check("累计付款 3 到 100（含两端）", UserFilter{PaidMin: dec("3"), PaidMax: dec("100")}, a, d)
	check("累计付款为 0（区间含 0，用排除名单）", UserFilter{PaidMax: dec("0")}, b)
	check("累计付款不多于 3（含没订单的人）", UserFilter{PaidMax: dec("3")}, b, d)
	check("累计付款区间没有人", UserFilter{PaidMin: dec("1000")})
	check("累计付款加余额取交集", UserFilter{PaidMin: dec("10"), BalanceMax: dec("100")}, a)
}

func TestPGListUsersTrafficAndPaidSort(t *testing.T) {
	_, f, u, list := sortEnv(t)
	a, b, c, d := u[0], u[1], u[2], u[3]
	f.subs.trafficUsed = map[uuid.UUID]int64{a.ID: 5, c.ID: 900, d.ID: 100}
	f.subs.online = map[uuid.UUID]int{b.ID: 2, d.ID: 7}
	f.orders.stats = map[uuid.UUID]OrderStat{
		a.ID: {Paid: decimal.RequireFromString("100")},
		c.ID: {Paid: decimal.RequireFromString("250.50")},
		d.ID: {Paid: decimal.RequireFromString("3")},
	}
	for _, tc := range []struct {
		name string
		srt  UserSort
		want string
	}{
		{"已用流量从多到少，没有订阅的排最后", UserSort{Key: SortTraffic, Desc: true}, "cdab"},
		{"已用流量从少到多，没有订阅的仍排最后", UserSort{Key: SortTraffic}, "adcb"},
		{"累计付款从多到少，没订单的按 0", UserSort{Key: SortPaid, Desc: true}, "cadb"},
		{"累计付款从少到多，没订单的按 0 排最前", UserSort{Key: SortPaid}, "bdac"},
		{"在线设备从多到少，没有在线的按 0、并列按注册时间倒序", UserSort{Key: SortOnline, Desc: true}, "dbca"},
		{"在线设备从少到多，没有在线的按 0 排最前", UserSort{Key: SortOnline}, "cabd"},
	} {
		rows, total, err := list(UserFilter{}, tc.srt, 50, 0)
		if err != nil {
			t.Fatalf("%s：%v", tc.name, err)
		}
		if got := order(rows, u); got != tc.want || total != 4 {
			t.Fatalf("%s：顺序 %s（共 %d），期望 %s（共 4）", tc.name, got, total, tc.want)
		}
	}
	// 在线计数读失败时列表照实报错，不悄悄退回注册时间排序
	f.subs.onlineErr = errors.New("在线计数读失败")
	if _, _, err := list(UserFilter{}, UserSort{Key: SortOnline, Desc: true}, 50, 0); err == nil {
		t.Fatal("在线计数读失败时按在线设备排序应报错")
	}
	f.subs.onlineErr = nil
	// 排序和筛选一起：只看累计付款不少于 10 的，再按已用流量从多到少
	f.subs.trafficIDs = nil
	rows, total, err := list(UserFilter{PaidMin: ptr(decimal.NewFromInt(10))}, UserSort{Key: SortTraffic, Desc: true}, 50, 0)
	if err != nil || total != 2 || order(rows, u) != "ca" {
		t.Fatalf("筛选加排序：%s，共 %d，%v", order(rows, u), total, err)
	}
}

func TestPGListUsersTrafficAndPaidValidation(t *testing.T) {
	e, ctx, _ := adminEnv(t)
	actx := adminCtx(t, e, ctx)
	neg, one, zero := decimal.RequireFromString("-0.01"), decimal.RequireFromString("1"), decimal.Zero
	cases := map[string]struct {
		f     UserFilter
		field string
	}{
		"已用下限为负":      {UserFilter{TrafficUsedMin: ptr(int64(-1))}, "traffic_used_min"},
		"已用上限为负":      {UserFilter{TrafficUsedMax: ptr(int64(-1))}, "traffic_used_max"},
		"已用下限太大":      {UserFilter{TrafficUsedMin: ptr(int64(1) << 51)}, "traffic_used_min"},
		"已用上限小于下限":    {UserFilter{TrafficUsedMin: ptr(int64(10)), TrafficUsedMax: ptr(int64(9))}, "traffic_used_max"},
		"已用比例为 0":     {UserFilter{TrafficPctMin: ptr(0)}, "traffic_pct_min"},
		"已用比例超过 1000": {UserFilter{TrafficPctMin: ptr(1001)}, "traffic_pct_min"},
		"累计付款下限为负":    {UserFilter{PaidMin: &neg}, "paid_min"},
		"累计付款上限为负":    {UserFilter{PaidMax: &neg}, "paid_max"},
		"累计付款上限小于下限":  {UserFilter{PaidMin: &one, PaidMax: &zero}, "paid_max"},
	}
	for name, c := range cases {
		_, _, err := e.svc.ListUsers(actx, c.f, UserSort{}, 10, 0)
		if codeOf(err) != errs.ValidationFailed || fieldsOf(err)[c.field] == "" {
			t.Fatalf("%s：应 422 并标 %s，实际 %v", name, c.field, err)
		}
	}
	// 区间相等是合法的
	if _, _, err := e.svc.ListUsers(actx, UserFilter{TrafficUsedMin: ptr(int64(5)), TrafficUsedMax: ptr(int64(5)), PaidMin: &one, PaidMax: &one}, UserSort{}, 10, 0); err != nil {
		t.Fatalf("上下限相等应通过：%v", err)
	}
}
