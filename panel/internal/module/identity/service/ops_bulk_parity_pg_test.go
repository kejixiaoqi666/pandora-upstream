package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// 批量运营（预览、导出、群发收件人、封禁）与用户列表是同一套筛选：同一个 UserFilter，
// 列表的总数 = 预览人数 = 导出行数 = 群发收件人数 = 封禁命中数。
func TestPGBulkMatchesListFilter(t *testing.T) {
	e, ctx, f := adminEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)

	a := e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	b := e.mkUser(t, ctx, uniqEmail(t, tag+"-b"), "Passw0rdLong1")
	c := e.mkUser(t, ctx, uniqEmail(t, tag+"-c"), "Passw0rdLong1")
	d := e.mkUser(t, ctx, tag+"-d@Other.Example.test", "Passw0rdLong1")

	day := func(y int, m time.Month, dd int) time.Time { return time.Date(y, m, dd, 0, 0, 0, 0, time.UTC) }
	for _, s := range []struct {
		id      uuid.UUID
		created time.Time
		login   *time.Time
		note    *string
	}{
		{a.ID, day(2026, 1, 10), ptr(day(2026, 10, 10)), ptr("VIP 客户")},
		{b.ID, day(2026, 3, 10), nil, nil},
		{c.ID, day(2026, 6, 10), ptr(day(2026, 9, 1)), nil},
		{d.ID, day(2026, 8, 10), nil, ptr("备注")},
	} {
		if err := e.exec(ctx, `UPDATE users SET created_at = ?, last_login_at = ?, admin_note = ? WHERE id = ?`,
			s.created, s.login, s.note, s.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, invitee := range []uuid.UUID{b.ID, c.ID} {
		if err := e.svc.AdminSetReferrer(actx, invitee, &a.ID, "批量运营与列表同一套筛选的用例"); err != nil {
			t.Fatal(err)
		}
	}
	// 订阅与余额条件的数据在别的模块：假端口给定
	f.subs.trials = []uuid.UUID{b.ID}
	f.wallets.bal[a.ID] = decimal.NewFromInt(50)
	f.wallets.bal[c.ID] = decimal.NewFromInt(5)

	from, to := day(2026, 2, 1), day(2026, 7, 1)
	ten := decimal.NewFromInt(10)
	planID := uuid.New()
	cases := []struct {
		name  string
		setup func()
		f     UserFilter
		want  int64
	}{
		{"有邀请人", nil, UserFilter{HasReferrer: ptr(true)}, 2},
		{"邀请人至少 2 人", nil, UserFilter{InviteesMin: 2}, 1},
		{"邮箱域名", nil, UserFilter{EmailDomain: "other.example.test"}, 1},
		{"注册区间", nil, UserFilter{CreatedFrom: &from, CreatedTo: &to}, 2},
		{"从没登录过", nil, UserFilter{NeverLoggedIn: ptr(true)}, 2},
		{"有备注", nil, UserFilter{HasNote: ptr(true)}, 2},
		{"备注片段", nil, UserFilter{Note: "vip"}, 1},
		{"领过试用", nil, UserFilter{Trial: ptr(true)}, 1},
		{"没领过试用", nil, UserFilter{Trial: ptr(false)}, 3},
		{"余额不超过 10（含无户头）", nil, UserFilter{BalanceMax: &ten}, 3},
		{"余额不少于 10", nil, UserFilter{BalanceMin: &ten}, 1},
		{"已用流量", func() { f.subs.trafficIDs = []uuid.UUID{b.ID, c.ID} }, UserFilter{TrafficUsedMin: ptr(int64(1))}, 2},
		{"累计付款不少于 10", func() { f.orders.stats = map[uuid.UUID]OrderStat{a.ID: {Orders: 2, Paid: decimal.NewFromInt(50)}} }, UserFilter{PaidMin: &ten}, 1},
		{"累计付款不多于 10（含没订单的人）", nil, UserFilter{PaidMax: &ten}, 3},
		{"套餐", func() { f.subs.ids, f.subs.exclude = []uuid.UUID{a.ID, d.ID}, false }, UserFilter{PlanID: &planID}, 2},
		{"没有订阅", func() { f.subs.ids, f.subs.exclude = []uuid.UUID{a.ID}, true }, UserFilter{SubState: "none"}, 3},
		{"多项叠加", func() { f.subs.ids, f.subs.exclude = []uuid.UUID{b.ID, c.ID}, false },
			UserFilter{HasReferrer: ptr(true), SubState: "active", Statuses: []string{StatusActive}, Trial: ptr(false)}, 1},
	}
	for _, tc := range cases {
		if tc.setup != nil {
			tc.setup()
		}
		fl := tc.f
		fl.Query = tag

		rows, total, err := e.svc.ListUsers(actx, fl, UserSort{}, 50, 0)
		if err != nil || total != tc.want || int64(len(rows)) != tc.want {
			t.Fatalf("%s: 列表 total=%d rows=%d want=%d err=%v", tc.name, total, len(rows), tc.want, err)
		}
		prev, err := e.svc.PreviewBulk(actx, fl)
		if err != nil || prev.Total != total {
			t.Fatalf("%s: 预览 %d 与列表 %d 不一致 err=%v", tc.name, prev.Total, total, err)
		}
		exp, err := e.svc.ExportUsers(actx, fl, 100)
		if err != nil || int64(len(exp)) != total {
			t.Fatalf("%s: 导出 %d 行与列表 %d 不一致 err=%v", tc.name, len(exp), total, err)
		}
		rec, n, err := e.svc.BulkRecipients(actx, fl, 100)
		if err != nil || n != total || int64(len(rec)) != total {
			t.Fatalf("%s: 收件人 %d/%d 与列表 %d 不一致 err=%v", tc.name, len(rec), n, total, err)
		}
	}

	// 封禁命中的就是列表里那一批：邀请人是 a 的 b、c
	f.subs.ids, f.subs.exclude = nil, false
	ban := UserFilter{Query: tag, HasReferrer: ptr(true)}
	res, err := e.svc.BulkBan(actx, ban, 2, "批量运营与列表同一套筛选的封禁用例")
	if err != nil || res.Banned != 2 {
		t.Fatalf("封禁 %+v err=%v", res, err)
	}
	for _, id := range []uuid.UUID{b.ID, c.ID} {
		if u, err := e.svc.Get(ctx, id); err != nil || u.Status != StatusBanned {
			t.Fatalf("%s 应被封禁：%v %v", id, u.Status, err)
		}
	}
	if u, err := e.svc.Get(ctx, a.ID); err != nil || u.Status != StatusActive {
		t.Fatalf("a 不该被封：%v %v", u.Status, err)
	}
}

// 批量运营的状态规矩：不给状态时不圈已注销账号；已注销不能当筛选值。
func TestPGBulkNeverMatchesDeleted(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)
	_ = e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	gone := e.mkUser(t, ctx, uniqEmail(t, tag+"-gone"), "Passw0rdLong1")
	if err := e.exec(ctx, `UPDATE users SET status = 'deleted', deleted_at = now() WHERE id = ?`, gone.ID); err != nil {
		t.Fatal(err)
	}

	// 11-12 起列表不选状态也不含已注销，与批量同一批人（选「已注销」才看得到，见 TestPGListUsersDefaultExcludesDeleted）
	if _, total, err := e.svc.ListUsers(actx, UserFilter{Query: tag}, UserSort{}, 50, 0); err != nil || total != 1 {
		t.Fatalf("列表不带状态应不含已注销：total=%d err=%v", total, err)
	}
	prev, err := e.svc.PreviewBulk(actx, UserFilter{Query: tag})
	if err != nil || prev.Total != 1 {
		t.Fatalf("批量不圈已注销：total=%d err=%v", prev.Total, err)
	}
	_, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag, Statuses: []string{StatusDeleted}})
	if codeOf(err) != errs.ValidationFailed || fieldsOf(err)["status"] == "" {
		t.Fatalf("已注销不能当批量状态：%v", err)
	}
}
