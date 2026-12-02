package service

import (
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// sortEnv 建 4 个用户 a b c d（注册时间依次变晚）并给假端口灌好余额、到期时间、邀请关系，返回按字母序的用户。
//
//	最近登录  a 10-10、b 无、c 09-01、d 无
//	余额      a 10.00、b 0、c 250.50、d 3.00
//	到期      a 11-20、b 11-05、c 无订阅、d 11-12
//	邀请人数  a 2（b、c）、b 1（d）、c 0、d 0
func sortEnv(t *testing.T) (*env, *opsFakes, []User, func(UserFilter, UserSort, int, int) ([]UserListItem, int64, error)) {
	t.Helper()
	e, ctx, f := adminEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)
	u := make([]User, 4)
	for i, n := range []string{"a", "b", "c", "d"} {
		u[i] = e.mkUser(t, ctx, uniqEmail(t, tag+"-"+n), "Passw0rdLong1")
	}
	day := func(m time.Month, dd int) time.Time { return time.Date(2026, m, dd, 0, 0, 0, 0, time.UTC) }
	logins := []*time.Time{ptr(day(10, 10)), nil, ptr(day(9, 1)), nil}
	for i, x := range u {
		if err := e.exec(ctx, `UPDATE users SET created_at = ?, last_login_at = ? WHERE id = ?`, day(1+time.Month(i)*2, 10), logins[i], x.ID); err != nil {
			t.Fatal(err)
		}
	}
	for i, v := range []string{"10.00", "0", "250.50", "3.00"} {
		f.wallets.bal[u[i].ID] = decimal.RequireFromString(v)
	}
	f.subs.current[u[0].ID] = CurrentSub{PeriodEnd: day(11, 20)}
	f.subs.current[u[1].ID] = CurrentSub{PeriodEnd: day(11, 5)}
	f.subs.current[u[3].ID] = CurrentSub{PeriodEnd: day(11, 12)}
	reason := "pg 排序用例设置邀请人"
	for _, p := range [][2]int{{1, 0}, {2, 0}, {3, 1}} {
		if err := e.svc.AdminSetReferrer(actx, u[p[0]].ID, &u[p[1]].ID, reason); err != nil {
			t.Fatal(err)
		}
	}
	list := func(fl UserFilter, srt UserSort, limit, offset int) ([]UserListItem, int64, error) {
		fl.Query = tag
		return e.svc.ListUsers(actx, fl, srt, limit, offset)
	}
	return e, f, u, list
}

// order 把一页结果按顺序写成 a b c d 的字母串。
func order(rows []UserListItem, u []User) string {
	var b strings.Builder
	for _, r := range rows {
		for i, x := range u {
			if r.ID == x.ID {
				b.WriteByte(byte('a' + i))
			}
		}
	}
	return b.String()
}

func TestPGListUsersSort(t *testing.T) {
	_, _, u, list := sortEnv(t)
	for _, c := range []struct {
		name string
		srt  UserSort
		want string
	}{
		{"缺省：注册时间新的在前", UserSort{}, "dcba"},
		{"注册时间从早到晚", UserSort{Key: SortCreated}, "abcd"},
		{"注册时间从晚到早", UserSort{Key: SortCreated, Desc: true}, "dcba"},
		{"最近登录新的在前，没登录过的排最后", UserSort{Key: SortLastLogin, Desc: true}, "acdb"},
		{"最近登录旧的在前，没登录过的仍排最后", UserSort{Key: SortLastLogin}, "cadb"},
		{"余额从多到少", UserSort{Key: SortBalance, Desc: true}, "cadb"},
		{"余额从少到多", UserSort{Key: SortBalance}, "bdac"},
		{"到期早的在前，没订阅的排最后", UserSort{Key: SortExpire}, "bdac"},
		{"到期晚的在前，没订阅的仍排最后", UserSort{Key: SortExpire, Desc: true}, "adbc"},
		{"邀请人数从多到少，并列的新注册在前", UserSort{Key: SortInvitees, Desc: true}, "abdc"},
		{"邀请人数从少到多，并列的新注册在前", UserSort{Key: SortInvitees}, "dcba"},
	} {
		rows, total, err := list(UserFilter{}, c.srt, 50, 0)
		if err != nil {
			t.Fatalf("%s：%v", c.name, err)
		}
		if got := order(rows, u); got != c.want || total != 4 {
			t.Fatalf("%s：顺序 %s（共 %d），期望 %s（共 4）", c.name, got, total, c.want)
		}
	}

	// 分页接在排序后面：余额从多到少 c a d b，第 2 页（每页 2 个）是 d b
	rows, total, err := list(UserFilter{}, UserSort{Key: SortBalance, Desc: true}, 2, 2)
	if err != nil || total != 4 || order(rows, u) != "db" {
		t.Fatalf("按余额排序的第 2 页：%s，共 %d，%v", order(rows, u), total, err)
	}
	rows, total, err = list(UserFilter{}, UserSort{Key: SortBalance, Desc: true}, 2, 10)
	if err != nil || total != 4 || len(rows) != 0 {
		t.Fatalf("越过末页应得空页：%d 行，共 %d，%v", len(rows), total, err)
	}
	// 排序与筛选一起：只看登录过的，再按余额从少到多
	rows, total, err = list(UserFilter{NeverLoggedIn: ptr(false)}, UserSort{Key: SortBalance}, 50, 0)
	if err != nil || total != 2 || order(rows, u) != "ac" {
		t.Fatalf("筛选加排序：%s，共 %d，%v", order(rows, u), total, err)
	}
	// 排序后列表行的订阅与余额仍是这一页自己的
	rows, _, err = list(UserFilter{}, UserSort{Key: SortBalance, Desc: true}, 1, 0)
	if err != nil || len(rows) != 1 || !rows[0].Balance.Equal(decimal.RequireFromString("250.50")) {
		t.Fatalf("第一行应是余额 250.50 的 c：%+v %v", rows, err)
	}

	_, _, err = list(UserFilter{}, UserSort{Key: "email"}, 10, 0)
	if codeOf(err) != errs.ValidationFailed || fieldsOf(err)["sort"] == "" {
		t.Fatalf("不认识的排序键应 422 标 sort：%v", err)
	}
}

func TestPGListUsersSubscriptionAndMoneyFilters(t *testing.T) {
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

	check("余额不少于 1 元", UserFilter{BalanceMin: dec("1")}, a, c, d)
	check("余额不少于 10 元（含边界）", UserFilter{BalanceMin: dec("10.00")}, a, c)
	check("余额在 5 到 100 元之间", UserFilter{BalanceMin: dec("5"), BalanceMax: dec("100")}, a)
	check("余额为 0（区间含 0，用排除名单）", UserFilter{BalanceMax: dec("0")}, b)
	check("余额不多于 5 元", UserFilter{BalanceMax: dec("5")}, b, d)
	check("余额区间没有人", UserFilter{BalanceMin: dec("1000")})

	f.subs.trials = []uuid.UUID{b.ID, d.ID}
	check("领过注册试用", UserFilter{Trial: ptr(true)}, b, d)
	check("没领过注册试用", UserFilter{Trial: ptr(false)}, a, c)
	check("试用加余额取交集", UserFilter{Trial: ptr(true), BalanceMin: dec("1")}, d)

	// 套餐与到期时间交给订阅端口：这里只核对条件原样传到了端口，命中集合由端口决定
	f.subs.ids, f.subs.exclude = []uuid.UUID{a.ID, d.ID}, false
	plan := uuid.New()
	from, to := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	check("套餐加到期区间", UserFilter{PlanID: &plan, ExpireFrom: &from, ExpireTo: &to}, a, d)
	if got := f.subs.lastFilter; got.PlanID == nil || *got.PlanID != plan || got.ExpireFrom == nil || !got.ExpireFrom.Equal(from) ||
		got.ExpireTo == nil || !got.ExpireTo.Equal(to) || got.State != "" {
		t.Fatalf("订阅端口收到的条件不对：%+v", got)
	}
	check("套餐加余额", UserFilter{PlanID: &plan, BalanceMin: dec("5")}, a)
}

func TestPGListUsersSubscriptionAndMoneyValidation(t *testing.T) {
	e, ctx, _ := adminEnv(t)
	actx := adminCtx(t, e, ctx)
	t1, t2 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	neg, one := decimal.RequireFromString("-0.01"), decimal.RequireFromString("1")
	zero := decimal.Zero
	plan := uuid.New()
	cases := map[string]struct {
		f     UserFilter
		field string
	}{
		"到期起止倒置":    {UserFilter{ExpireFrom: &t1, ExpireTo: &t2}, "expire_to"},
		"到期起止相等":    {UserFilter{ExpireFrom: &t1, ExpireTo: &t1}, "expire_to"},
		"没有订阅又按套餐筛": {UserFilter{SubState: "none", PlanID: &plan}, "sub_state"},
		"没有订阅又按到期筛": {UserFilter{SubState: "none", ExpireTo: &t1}, "sub_state"},
		"余额下限为负":    {UserFilter{BalanceMin: &neg}, "balance_min"},
		"余额上限为负":    {UserFilter{BalanceMax: &neg}, "balance_max"},
		"余额上限小于下限":  {UserFilter{BalanceMin: &one, BalanceMax: &zero}, "balance_max"},
	}
	for name, c := range cases {
		_, _, err := e.svc.ListUsers(actx, c.f, UserSort{}, 10, 0)
		if codeOf(err) != errs.ValidationFailed || fieldsOf(err)[c.field] == "" {
			t.Fatalf("%s：应 422 并标 %s，实际 %v", name, c.field, err)
		}
	}
}
