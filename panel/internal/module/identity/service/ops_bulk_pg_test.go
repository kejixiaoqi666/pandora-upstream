package service

import (
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func bulkTag(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "bulk" + hex.EncodeToString(b)
}

func TestPGBulkFilterStatusAndGroup(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)

	_ = e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	b := e.mkUser(t, ctx, uniqEmail(t, tag+"-b"), "Passw0rdLong1")
	c := e.mkUser(t, ctx, uniqEmail(t, tag+"-c"), "Passw0rdLong1")
	if err := e.exec(ctx, `UPDATE users SET status = ? WHERE id = ?`, StatusSuspended, b.ID); err != nil {
		t.Fatal(err)
	}
	gid, err := e.svc.CreateGroup(actx, "", "bulk-grp-"+tag, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AssignGroup(actx, c.ID, &gid); err != nil {
		t.Fatal(err)
	}

	q := UserFilter{Query: tag}
	prev, err := e.svc.PreviewBulk(actx, q)
	if err != nil || prev.Total != 3 {
		t.Fatalf("all total=%d err=%v", prev.Total, err)
	}

	prev, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag, Statuses: []string{StatusSuspended}})
	if err != nil || prev.Total != 1 || len(prev.Samples) != 1 || prev.Samples[0].Email != b.Email {
		t.Fatalf("suspended %+v err=%v", prev, err)
	}

	prev, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag, GroupID: &gid})
	if err != nil || prev.Total != 1 || len(prev.Samples) != 1 || prev.Samples[0].Email != c.Email {
		t.Fatalf("group %+v err=%v", prev, err)
	}

	_, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag, Statuses: []string{"pending"}})
	if codeOf(err) != errs.ValidationFailed || fieldsOf(err)["status"] == "" {
		t.Fatalf("pending status: %v fields=%v", err, fieldsOf(err))
	}

	// 已注销账号批量运营不圈，也不许当筛选值
	_, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag, Statuses: []string{StatusDeleted}})
	if codeOf(err) != errs.ValidationFailed || fieldsOf(err)["status"] == "" {
		t.Fatalf("deleted status: %v", err)
	}

	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	_, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag, ExpireFrom: &day, ExpireTo: &day})
	if codeOf(err) != errs.ValidationFailed || fieldsOf(err)["expire_to"] == "" {
		t.Fatalf("expire range: %v", err)
	}

	_, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag, SubState: "x"})
	if codeOf(err) != errs.ValidationFailed || fieldsOf(err)["sub_state"] == "" {
		t.Fatalf("sub_state: %v", err)
	}

	neg := decimal.NewFromInt(-1)
	_, err = e.svc.PreviewBulk(actx, UserFilter{
		Query: tag, SubState: "x", CreatedFrom: &day, CreatedTo: &day, BalanceMin: &neg,
	})
	if codeOf(err) != errs.ValidationFailed {
		t.Fatalf("multi: %v", err)
	}
	f := fieldsOf(err)
	if f["sub_state"] == "" || f["created_to"] == "" || f["balance_min"] == "" {
		t.Fatalf("want three fields, got %v", f)
	}
}

func TestPGBulkSubFilterAndSamples(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)

	a := e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	b := e.mkUser(t, ctx, uniqEmail(t, tag+"-b"), "Passw0rdLong1")
	c := e.mkUser(t, ctx, uniqEmail(t, tag+"-c"), "Passw0rdLong1")

	fs.ids = []uuid.UUID{a.ID}
	fs.exclude = false
	prev, err := e.svc.PreviewBulk(actx, UserFilter{Query: tag, SubState: "active"})
	if err != nil || prev.Total != 1 {
		t.Fatalf("active sub total=%d err=%v", prev.Total, err)
	}
	if fs.lastFilter.State != "active" {
		t.Fatalf("filter state %q", fs.lastFilter.State)
	}

	fs.ids = []uuid.UUID{a.ID, b.ID}
	fs.exclude = true
	prev, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag, SubState: "none"})
	if err != nil || prev.Total != 1 || len(prev.Samples) != 1 || prev.Samples[0].Email != c.Email {
		t.Fatalf("none %+v err=%v", prev, err)
	}

	callsBefore := fs.filterCalls
	prev, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag})
	if err != nil || prev.Total != 3 {
		t.Fatalf("no sub total=%d err=%v", prev.Total, err)
	}
	if fs.filterCalls != callsBefore {
		t.Fatalf("无订阅条件不应再调端口: filterCalls %d want %d", fs.filterCalls, callsBefore)
	}

	fs.ids = nil
	fs.exclude = false
	prev, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag, SubState: "active"})
	if err != nil || prev.Total != 0 {
		t.Fatalf("empty ids total=%d err=%v", prev.Total, err)
	}

	pe := time.Now().UTC().Add(30 * 24 * time.Hour).Truncate(time.Second)
	fs.current[a.ID] = CurrentSub{PlanName: "月付", PeriodEnd: pe, Live: true, LiveCount: 2}
	prev, err = e.svc.PreviewBulk(actx, UserFilter{Query: tag})
	if err != nil {
		t.Fatal(err)
	}
	var gotA, gotB *BulkSample
	for _, s := range prev.Samples {
		switch s.Email {
		case a.Email:
			gotA = &s
		case b.Email:
			gotB = &s
		}
	}
	if gotA == nil || gotA.PlanName == nil || *gotA.PlanName != "月付" || gotA.PeriodEnd == nil {
		t.Fatalf("A sample %+v", gotA)
	}
	if gotB == nil || gotB.PlanName != nil || gotB.PeriodEnd != nil {
		t.Fatalf("B sample %+v", gotB)
	}
}

func TestPGListUsersSubState(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)

	a := e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	_ = e.mkUser(t, ctx, uniqEmail(t, tag+"-b"), "Passw0rdLong1")

	fs.ids = []uuid.UUID{a.ID}
	fs.exclude = false
	rows, total, err := e.svc.ListUsers(actx, UserFilter{Query: tag, SubState: "active"}, UserSort{}, 50, 0)
	if err != nil || total != 1 || len(rows) != 1 || rows[0].ID != a.ID {
		t.Fatalf("list active total=%d rows=%d err=%v", total, len(rows), err)
	}

	_, _, err = e.svc.ListUsers(actx, UserFilter{Query: tag, SubState: "x"}, UserSort{}, 50, 0)
	if codeOf(err) != errs.ValidationFailed {
		t.Fatalf("bad sub_state: %v", err)
	}
}

func TestPGExportUsers(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)

	a := e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	_ = e.mkUser(t, ctx, uniqEmail(t, tag+"-b"), "Passw0rdLong1")
	c := e.mkUser(t, ctx, uniqEmail(t, tag+"-c"), "Passw0rdLong1")
	gid, err := e.svc.CreateGroup(actx, "", "ex-grp-"+tag, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AssignGroup(actx, c.ID, &gid); err != nil {
		t.Fatal(err)
	}
	fs.current[a.ID] = CurrentSub{LiveCount: 2, Live: true, PlanName: "p"}

	rows, err := e.svc.ExportUsers(actx, UserFilter{Query: tag}, 2)
	if err != nil || len(rows) != 2 {
		t.Fatalf("export len=%d err=%v", len(rows), err)
	}
	if rows[0].CreatedAt.Before(rows[1].CreatedAt) {
		t.Fatalf("order: %v before %v", rows[0].CreatedAt, rows[1].CreatedAt)
	}

	var cnt int64
	var maxRows *int
	if err := e.row(ctx, `SELECT count(*), max((data->>'rows')::int) FROM audit_events WHERE action = 'user.bulk_exported'`).
		Scan(&cnt, &maxRows); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 || maxRows == nil || *maxRows != 2 {
		t.Fatalf("audit cnt=%d maxRows=%v", cnt, maxRows)
	}

	all, err := e.svc.ExportUsers(actx, UserFilter{Query: tag}, 0)
	if err != nil || len(all) != 3 {
		t.Fatalf("limit0 len=%d err=%v", len(all), err)
	}
	// 同一事务里注册时间相同，按 id 倒序取前 2 行时 A（最早建）不在里面，所以在全量里核对 A 与 C
	var aRow *ExportRow
	for i := range all {
		if all[i].Email == a.Email {
			aRow = &all[i]
		}
		if all[i].Email == c.Email && all[i].GroupName != "ex-grp-"+tag {
			t.Fatalf("C group %q", all[i].GroupName)
		}
	}
	if aRow == nil || aRow.ActiveSubs != 2 {
		t.Fatalf("A subs %+v", aRow)
	}
}

func TestPGBulkRecipients(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	actx := adminCtx(t, e, ctx)
	tag := bulkTag(t)

	a := e.mkUser(t, ctx, uniqEmail(t, tag+"-a"), "Passw0rdLong1")
	_ = e.mkUser(t, ctx, uniqEmail(t, tag+"-b"), "Passw0rdLong1")
	_ = e.mkUser(t, ctx, uniqEmail(t, tag+"-c"), "Passw0rdLong1")
	pe := time.Now().UTC().Add(7 * 24 * time.Hour)
	fs.current[a.ID] = CurrentSub{PlanName: "月付", PeriodEnd: pe, Live: true, LiveCount: 1}

	rec, total, err := e.svc.BulkRecipients(actx, UserFilter{Query: tag}, 2)
	if err != nil || rec != nil || total != 3 {
		t.Fatalf("over max rec=%v total=%d err=%v", rec, total, err)
	}

	rec, total, err = e.svc.BulkRecipients(actx, UserFilter{Query: tag}, 10)
	if err != nil || total != 3 || len(rec) != 3 {
		t.Fatalf("recipients len=%d total=%d err=%v", len(rec), total, err)
	}
	var aRec *BulkRecipient
	for i := range rec {
		if rec[i].UserID == a.ID {
			aRec = &rec[i]
		}
	}
	if aRec == nil || aRec.PlanName != "月付" || aRec.PeriodEnd == nil {
		t.Fatalf("A recipient %+v", aRec)
	}
}

func TestUserFilterDigestOnlyNonEmpty(t *testing.T) {
	gid := uuid.New()
	plan := uuid.New()
	yes := true
	t0 := time.Date(2026, 11, 1, 8, 0, 0, 0, time.FixedZone("x", 8*3600))
	lo, hi := decimal.NewFromInt(5), decimal.RequireFromString("20.5")
	d := UserFilterDigest(UserFilter{
		Query: " q ", Statuses: []string{StatusActive}, GroupID: &gid, SubState: "none",
		EmailVerified: &yes, EmailDomain: "example.test", CreatedFrom: &t0, CreatedTo: &t0,
		LastLoginFrom: &t0, LastLoginTo: &t0, NeverLoggedIn: &yes, HasReferrer: &yes, Referrer: "r",
		InviteesMin: 2, HasNote: &yes, Note: "n", PlanID: &plan, ExpireFrom: &t0, ExpireTo: &t0,
		Trial: &yes, BalanceMin: &lo, BalanceMax: &hi,
		TrafficUsedMin: ptr(int64(100)), TrafficUsedMax: ptr(int64(900)), TrafficPctMin: ptr(80), PaidMin: &lo, PaidMax: &hi,
	})
	if len(d) != 27 {
		t.Fatalf("full digest keys=%d %v", len(d), d)
	}
	if d["q"] != "q" || d["created_from"] != "2026-11-01T00:00:00Z" || d["balance_min"] != "5.00" || d["balance_max"] != "20.50" ||
		d["group_id"] != gid.String() || d["traffic_used_min"] != int64(100) || d["traffic_used_max"] != int64(900) ||
		d["traffic_pct_min"] != 80 || d["paid_min"] != "5.00" || d["paid_max"] != "20.50" {
		t.Fatalf("digest %v", d)
	}
	if got := UserFilterDigest(UserFilter{NoGroup: true})["group_id"]; got != "none" {
		t.Fatalf("no group: %v", got)
	}
	// 只有空白的文字、零邀请人数不算条件
	if empty := UserFilterDigest(UserFilter{Query: "  ", Referrer: " ", Note: "\t", SubState: ""}); len(empty) != 0 {
		t.Fatalf("empty digest %v", empty)
	}
	if empty := UserFilterDigest(UserFilter{}); len(empty) != 0 {
		t.Fatalf("empty digest %v", empty)
	}
}
