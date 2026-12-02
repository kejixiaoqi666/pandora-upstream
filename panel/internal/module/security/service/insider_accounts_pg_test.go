package service

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

type fakeSwitches struct{ on bool }

func (f *fakeSwitches) SwitchEnabled(context.Context, string) (bool, error) { return f.on, nil }

type fakeRotator struct {
	calls []uuid.UUID
	err   error
}

func (f *fakeRotator) RotateNodeIdentities(_ context.Context, id uuid.UUID) (int, error) {
	f.calls = append(f.calls, id)
	return 2, f.err
}

// 入组：写记录、换节点身份、进快照；重复入组什么都不再做；重读后快照仍在。
func TestInsiderAccountAddPG(t *testing.T) {
	e := newPGEnv(t)
	rot := &fakeRotator{}
	e.svc.UseNodeIdentityRotator(rot)
	e.svc.UseSwitches(&fakeSwitches{on: true})
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	u := e.user("insider@example.test")
	if e.svc.IsInsiderAccount(u) {
		t.Fatal("没入组前不该在快照里")
	}
	added, err := e.svc.AddInsiderAccount(e.ctx, u, "确认")
	if err != nil || !added || !e.svc.IsInsiderAccount(u) || len(rot.calls) != 1 {
		t.Fatalf("入组：%v %v 快照=%v 调用=%d", added, err, e.svc.IsInsiderAccount(u), len(rot.calls))
	}
	added, err = e.svc.AddInsiderAccount(e.ctx, u, "再来")
	if err != nil || added || len(rot.calls) != 1 {
		t.Fatalf("重复入组应什么都不做：%v %v 调用=%d", added, err, len(rot.calls))
	}
	if err := e.svc.Reload(e.ctx); err != nil || !e.svc.IsInsiderAccount(u) {
		t.Fatalf("重读后快照应还在：%v", err)
	}
	rows, err := e.svc.ListInsiderAccounts(e.ctx)
	if err != nil || len(rows) != 1 || rows[0].Email != "insider@example.test" || rows[0].Reason != "确认" {
		t.Fatalf("列表：%+v %v", rows, err)
	}
	// 事件只追加：库里拒绝改与删
	conn := testkit.DB(t).Conn(e.ctx)
	for _, sql := range []string{"DELETE FROM guard_insider_account_events", "UPDATE guard_insider_account_events SET reason = 'x'", "TRUNCATE guard_insider_account_events"} {
		if err := conn.Exec("SAVEPOINT ia").Error; err != nil {
			t.Fatal(err)
		}
		if conn.Exec(sql).Error == nil {
			t.Fatalf("%s 应被拒绝", sql)
		}
		if err := conn.Exec("ROLLBACK TO SAVEPOINT ia").Error; err != nil {
			t.Fatal(err)
		}
	}
}

// 换节点身份失败：整笔回滚，快照撤回，账号不在组里。
func TestInsiderAccountAddRollsBackOnRotateFailurePG(t *testing.T) {
	e := newPGEnv(t)
	e.svc.UseNodeIdentityRotator(&fakeRotator{err: errors.New("boom")})
	e.svc.UseSwitches(&fakeSwitches{on: true})
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	u := e.user("rollback@example.test")
	if _, err := e.svc.AddInsiderAccount(e.ctx, u, ""); err == nil {
		t.Fatal("换身份失败应报错")
	}
	if e.svc.IsInsiderAccount(u) {
		t.Fatal("失败后快照应撤回")
	}
}

// 发布开关关着：不能入组；已在组里的账号快照也不生效（照旧拿真订阅）；打开后重读才生效。
func TestInsiderAccountReleaseSwitchPG(t *testing.T) {
	e := newPGEnv(t)
	e.svc.UseNodeIdentityRotator(&fakeRotator{})
	sw := &fakeSwitches{on: true}
	e.svc.UseSwitches(sw)
	u := e.user("switch@example.test")
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.AddInsiderAccount(e.ctx, u, ""); err != nil {
		t.Fatal(err)
	}
	sw.on = false
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.svc.IsInsiderAccount(u) {
		t.Fatal("开关关着时组内账号不该走假线路")
	}
	if _, err := e.svc.AddInsiderAccount(e.ctx, e.user("other@example.test"), ""); err == nil {
		t.Fatal("开关关着时不能入组")
	}
	sw.on = true
	if err := e.svc.Reload(e.ctx); err != nil || !e.svc.IsInsiderAccount(u) {
		t.Fatalf("打开后重读应生效：%v", err)
	}
}

// 移出：追加移出事件、写审计、撤出快照；再移一次什么都不做；能再次入组（入组时再换一次节点身份）；
// 列表只剩当前在组的，原因取最后一次入组。
func TestInsiderAccountRemovePG(t *testing.T) {
	e := newPGEnv(t)
	rot := &fakeRotator{}
	e.svc.UseNodeIdentityRotator(rot)
	e.svc.UseSwitches(&fakeSwitches{on: true})
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	u, other := e.user("removed@example.test"), e.user("stays@example.test")
	for _, id := range []uuid.UUID{u, other} {
		if _, err := e.svc.AddInsiderAccount(e.ctx, id, "确认"); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := e.svc.RemoveInsiderAccount(e.ctx, u, "误判")
	if err != nil || !removed || e.svc.IsInsiderAccount(u) || !e.svc.IsInsiderAccount(other) {
		t.Fatalf("移出：%v %v 快照=%v 另一人=%v", removed, err, e.svc.IsInsiderAccount(u), e.svc.IsInsiderAccount(other))
	}
	if removed, err = e.svc.RemoveInsiderAccount(e.ctx, u, "再来"); err != nil || removed {
		t.Fatalf("不在组里再移出应什么都不做：%v %v", removed, err)
	}
	if err := e.svc.Reload(e.ctx); err != nil || e.svc.IsInsiderAccount(u) || !e.svc.IsInsiderAccount(other) {
		t.Fatalf("重读后：%v 移出的=%v 另一人=%v", err, e.svc.IsInsiderAccount(u), e.svc.IsInsiderAccount(other))
	}
	rows, err := e.svc.ListInsiderAccounts(e.ctx)
	if err != nil || len(rows) != 1 || rows[0].UserID != other {
		t.Fatalf("列表应只剩另一人：%+v %v", rows, err)
	}
	conn := testkit.DB(t).Conn(e.ctx)
	var audits int64
	if err := conn.Raw("SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?", ActionInsiderAccountRemove, u).Scan(&audits).Error; err != nil || audits != 1 {
		t.Fatalf("移出审计应恰好一条：%d %v", audits, err)
	}
	added, err := e.svc.AddInsiderAccount(e.ctx, u, "又确认")
	if err != nil || !added || !e.svc.IsInsiderAccount(u) || len(rot.calls) != 3 {
		t.Fatalf("再次入组：%v %v 快照=%v 换身份次数=%d", added, err, e.svc.IsInsiderAccount(u), len(rot.calls))
	}
	if rows, err = e.svc.ListInsiderAccounts(e.ctx); err != nil || len(rows) != 2 || rows[0].UserID != u || rows[0].Reason != "又确认" {
		t.Fatalf("再次入组后列表：%+v %v", rows, err)
	}
	var events int64
	if err := conn.Raw("SELECT count(*) FROM guard_insider_account_events WHERE user_id = ?", u).Scan(&events).Error; err != nil || events != 3 {
		t.Fatalf("事件应为 入组、移出、入组 三条：%d %v", events, err)
	}
}

// 发布开关暂停时也能移出；从没入组的账号移出返回 false。
func TestInsiderAccountRemoveWhileSwitchPausedPG(t *testing.T) {
	e := newPGEnv(t)
	e.svc.UseNodeIdentityRotator(&fakeRotator{})
	sw := &fakeSwitches{on: true}
	e.svc.UseSwitches(sw)
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	u := e.user("paused@example.test")
	if _, err := e.svc.AddInsiderAccount(e.ctx, u, ""); err != nil {
		t.Fatal(err)
	}
	sw.on = false
	if err := e.svc.Reload(e.ctx); err != nil {
		t.Fatal(err)
	}
	if removed, err := e.svc.RemoveInsiderAccount(e.ctx, u, ""); err != nil || !removed {
		t.Fatalf("暂停时移出：%v %v", removed, err)
	}
	sw.on = true
	if err := e.svc.Reload(e.ctx); err != nil || e.svc.IsInsiderAccount(u) {
		t.Fatalf("恢复开关后不该还在组里：%v", err)
	}
	if removed, err := e.svc.RemoveInsiderAccount(e.ctx, e.user("never@example.test"), ""); err != nil || removed {
		t.Fatalf("从没入组：%v %v", removed, err)
	}
}
