package service

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

func ptr[T any](v T) *T { return &v }

// idSet 把一页结果收成按 id 排序的串，方便和期望比。
func idSet(rows []UserListItem) string {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID.String()
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func wantSet(us ...User) string {
	ids := make([]string, len(us))
	for i, u := range us {
		ids[i] = u.ID.String()
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func TestPGListUsersIdentityFilters(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)

	a := e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	b := e.mkUser(t, ctx, uniqEmail(t, tag+"-b"), "Passw0rdLong1")
	c := e.mkUser(t, ctx, uniqEmail(t, tag+"-c"), "Passw0rdLong1")
	d := e.mkUser(t, ctx, fmt.Sprintf("%s-d@Other.Example.test", tag), "Passw0rdLong1")

	day := func(y int, m time.Month, dd int) time.Time { return time.Date(y, m, dd, 0, 0, 0, 0, time.UTC) }
	for _, s := range []struct {
		id      uuid.UUID
		created time.Time
		login   *time.Time
		verify  bool
		note    *string
	}{
		{a.ID, day(2026, 1, 10), ptr(day(2026, 10, 10)), true, ptr("VIP 客户")},
		{b.ID, day(2026, 3, 10), nil, false, nil},
		{c.ID, day(2026, 6, 10), ptr(day(2026, 9, 1)), true, ptr("   ")},
		{d.ID, day(2026, 8, 10), nil, false, ptr("100%_转义")},
	} {
		if err := e.exec(ctx, `UPDATE users SET created_at = ?, last_login_at = ?, admin_note = ?,
			email_verified_at = CASE WHEN ? THEN now() ELSE NULL END WHERE id = ?`, s.created, s.login, s.note, s.verify, s.id); err != nil {
			t.Fatal(err)
		}
	}
	reason := "pg 筛选用例设置邀请人"
	for _, invitee := range []uuid.UUID{b.ID, c.ID} {
		if err := e.svc.AdminSetReferrer(actx, invitee, &a.ID, reason); err != nil {
			t.Fatal(err)
		}
	}

	list := func(f UserFilter) []UserListItem {
		t.Helper()
		f.Query = tag
		rows, total, err := e.svc.ListUsers(actx, f, UserSort{}, 50, 0)
		if err != nil {
			t.Fatalf("%+v: %v", f, err)
		}
		if total != int64(len(rows)) {
			t.Fatalf("%+v: total %d 与行数 %d 不一致", f, total, len(rows))
		}
		return rows
	}
	check := func(name string, f UserFilter, want ...User) {
		t.Helper()
		if got := idSet(list(f)); got != wantSet(want...) {
			t.Fatalf("%s：命中 %s，期望 %s", name, got, wantSet(want...))
		}
	}

	check("不带身份条件", UserFilter{}, a, b, c, d)
	check("已验证邮箱", UserFilter{EmailVerified: ptr(true)}, a, c)
	check("未验证邮箱", UserFilter{EmailVerified: ptr(false)}, b, d)
	check("邮箱域名（大小写不敏感，带 @ 也行）", UserFilter{EmailDomain: "@OTHER.example.test"}, d)
	check("注册时间 [3 月, 7 月)", UserFilter{CreatedFrom: ptr(day(2026, 3, 10)), CreatedTo: ptr(day(2026, 6, 10))}, b)
	check("注册时间只有起点", UserFilter{CreatedFrom: ptr(day(2026, 6, 10))}, c, d)
	check("最近登录区间", UserFilter{LastLoginFrom: ptr(day(2026, 9, 1)), LastLoginTo: ptr(day(2026, 10, 1))}, c)
	check("从没登录过", UserFilter{NeverLoggedIn: ptr(true)}, b, d)
	check("登录过", UserFilter{NeverLoggedIn: ptr(false)}, a, c)
	check("有邀请人", UserFilter{HasReferrer: ptr(true)}, b, c)
	check("没有邀请人", UserFilter{HasReferrer: ptr(false)}, a, d)
	check("邀请人邮箱片段", UserFilter{Referrer: tag + "-a"}, b, c)
	check("邀请人 id", UserFilter{Referrer: a.ID.String()}, b, c)
	check("邀请人对不上", UserFilter{Referrer: "no-such-referrer"})
	check("邀请人数不少于 2", UserFilter{InviteesMin: 2}, a)
	check("邀请人数不少于 3", UserFilter{InviteesMin: 3})
	check("有备注（空白不算）", UserFilter{HasNote: ptr(true)}, a, d)
	check("没有备注", UserFilter{HasNote: ptr(false)}, b, c)
	check("备注包含", UserFilter{Note: "vip"}, a)
	check("备注里的 % 和 _ 当字面量", UserFilter{Note: "100%_"}, d)
	check("备注里的 % 不当通配", UserFilter{Note: "%"}, d)
	check("多个条件取交集", UserFilter{EmailVerified: ptr(true), HasReferrer: ptr(true)}, c)
	check("条件互相排斥得 0 人", UserFilter{EmailVerified: ptr(true), NeverLoggedIn: ptr(true)})

	// 列表行带上邀请关系与备注
	for _, r := range list(UserFilter{}) {
		switch r.ID {
		case a.ID:
			if r.InviteeCount != 2 || r.Referrer != nil || r.AdminNote == nil || *r.AdminNote != "VIP 客户" {
				t.Fatalf("a 行 %+v", r)
			}
		case b.ID, c.ID:
			if r.InviteeCount != 0 || r.Referrer == nil || r.Referrer.ID != a.ID || r.Referrer.Email != a.Email {
				t.Fatalf("被邀请人行 %+v", r)
			}
		case d.ID:
			if r.InviteeCount != 0 || r.Referrer != nil {
				t.Fatalf("d 行 %+v", r)
			}
		}
	}

	// 后台改过邀请人以生效视图为准：b 改成没有邀请人后不再算 a 的下线
	if err := e.svc.AdminSetReferrer(actx, b.ID, nil, reason); err != nil {
		t.Fatal(err)
	}
	check("改掉邀请人后", UserFilter{HasReferrer: ptr(true)}, c)
	check("改掉邀请人后邀请人数", UserFilter{InviteesMin: 2})
}

func TestPGListUsersIdentityFilterValidation(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	from, to := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	long := strings.Repeat("长", 201)
	cases := map[string]struct {
		f     UserFilter
		field string
	}{
		"注册时间起止相等":    {UserFilter{CreatedFrom: &from, CreatedTo: &to}, "created_to"},
		"登录时间起止倒置":    {UserFilter{LastLoginFrom: &to, LastLoginTo: ptr(from.Add(-time.Hour))}, "last_login_to"},
		"从没登录又限定登录时间": {UserFilter{NeverLoggedIn: ptr(true), LastLoginFrom: &from}, "never_logged_in"},
		"没邀请人又按邀请人筛":  {UserFilter{HasReferrer: ptr(false), Referrer: "x"}, "referrer"},
		"没备注又按备注筛":    {UserFilter{HasNote: ptr(false), Note: "x"}, "note"},
		"域名含非法字符":     {UserFilter{EmailDomain: "a b.com"}, "email_domain"},
		"邀请人数为负":      {UserFilter{InviteesMin: -1}, "invitees_min"},
		"邀请人数过大":      {UserFilter{InviteesMin: 1_000_001}, "invitees_min"},
		"搜索词太长":       {UserFilter{Query: long}, "q"},
		"备注太长":        {UserFilter{Note: long}, "note"},
		"邀请人太长":       {UserFilter{Referrer: long}, "referrer"},
		"状态不认识":       {UserFilter{Statuses: []string{"bogus"}}, "status"},
		"订阅状态不认识":     {UserFilter{SubState: "x"}, "sub_state"},
	}
	for name, c := range cases {
		_, _, err := e.svc.ListUsers(actx, c.f, UserSort{}, 10, 0)
		if codeOf(err) != errs.ValidationFailed || fieldsOf(err)[c.field] == "" {
			t.Fatalf("%s：应 422 并标 %s，实际 %v", name, c.field, err)
		}
	}
}
