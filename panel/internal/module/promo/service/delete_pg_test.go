package service

import (
	"errors"
	"testing"

	"github.com/google/uuid"
)

// 没被任何订单用过的券：预检说物理删除、引用 0；真删后券行与限定套餐都没了，审计留着券码。
func TestDeleteUnusedCouponPurgesPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	admin := newUser(t, e, ctx)
	plan := newPlan(t, e, ctx)
	spec := percentSpec(1000)
	spec.PlanIDs = []uuid.UUID{plan}
	code := randCode("DEL")
	actx := adminCtx(ctx, admin)
	id, _, err := e.svc.CreateCoupon(actx, code, spec)
	if err != nil {
		t.Fatal(err)
	}

	pre, err := e.svc.PreviewDelete(actx, id)
	if err != nil {
		t.Fatal(err)
	}
	if pre.Mode != DeletePurge || pre.Redemptions != 0 || pre.Active != 0 {
		t.Fatalf("预检 %+v，期望物理删除、引用 0", pre)
	}
	// 预检不改数据：券和限定套餐都还在
	var n int
	if err := e.row(ctx, `SELECT count(*) FROM coupon_plans WHERE coupon_id = ?`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("预检后 coupon_plans=%d err=%v", n, err)
	}

	mode, err := e.svc.DeleteCoupon(actx, id)
	if err != nil || mode != pre.Mode {
		t.Fatalf("删除 mode=%q err=%v，期望与预检一致 %q", mode, err, pre.Mode)
	}
	if err := e.row(ctx, `SELECT (SELECT count(*) FROM coupons WHERE id = ?) + (SELECT count(*) FROM coupon_plans WHERE coupon_id = ?)`, id, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("物理删除后还剩 %d 行 err=%v", n, err)
	}
	var auditCode string
	if err := e.row(ctx, `SELECT data->>'code' FROM audit_events WHERE action = ? AND resource_id = ?`, ActionDeleted, id).Scan(&auditCode); err != nil || auditCode != code {
		t.Fatalf("审计券码 %q err=%v", auditCode, err)
	}
	if _, err := e.svc.DeleteCoupon(actx, id); errCode(err) != "not_found" {
		t.Fatalf("再删 %v，期望 not_found", err)
	}
}

// 被订单用过的券（哪怕占用已释放）：预检说软删并给出引用数；删后留行停用、不在默认列表、deleted=1 能看到删除人，
// 订单侧按 id 取券码照常拿到原代码，券码不能再用、不能再启用、不能再删。
func TestDeleteUsedCouponSoftDeletesPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	admin := newUser(t, e, ctx)
	code := randCode("USED")
	actx := adminCtx(ctx, admin)
	id, _, err := e.svc.CreateCoupon(actx, code, func() Spec { s := fixedSpec("1.00"); s.MaxPerUser = 5; return s }())
	if err != nil {
		t.Fatal(err)
	}
	u := newUser(t, e, ctx)
	o1, o2 := newOrder(t, e, ctx, u), newOrder(t, e, ctx, u)
	if _, err := e.svc.Reserve(ctx, code, target(u, "10.00"), o1); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Release(ctx, o1.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Reserve(ctx, code, target(u, "10.00"), o2); err != nil {
		t.Fatal(err)
	}

	pre, err := e.svc.PreviewDelete(actx, id)
	if err != nil {
		t.Fatal(err)
	}
	if pre.Mode != DeleteSoft || pre.Redemptions != 2 || pre.Active != 1 {
		t.Fatalf("预检 %+v，期望软删、引用 2 条、有效 1 条", pre)
	}
	mode, err := e.svc.DeleteCoupon(actx, id)
	if err != nil || mode != pre.Mode {
		t.Fatalf("删除 mode=%q err=%v，期望与预检一致 %q", mode, err, pre.Mode)
	}

	var status string
	var deletedBy uuid.UUID
	if err := e.row(ctx, `SELECT status, deleted_by FROM coupons WHERE id = ? AND deleted_at IS NOT NULL`, id).Scan(&status, &deletedBy); err != nil {
		t.Fatal(err)
	}
	if status != StatusPaused || deletedBy != admin {
		t.Fatalf("软删后 status=%s deleted_by=%s", status, deletedBy)
	}
	codes, err := e.svc.Codes(ctx, []uuid.UUID{id})
	if err != nil || codes[id] != code {
		t.Fatalf("订单侧取券码 %v err=%v，期望原代码 %s", codes, err, code)
	}
	reds, err := e.svc.Redemptions(ctx, id)
	if err != nil || len(reds) != 2 {
		t.Fatalf("核销明细 %d 条 err=%v", len(reds), err)
	}

	live, _, err := e.svc.ListCoupons(ctx, ListFilter{Query: code}, 25, 0)
	if err != nil || len(live) != 0 {
		t.Fatalf("默认列表还有 %d 行 err=%v", len(live), err)
	}
	gone, _, err := e.svc.ListCoupons(ctx, ListFilter{Query: code, Deleted: true}, 25, 0)
	if err != nil || len(gone) != 1 {
		t.Fatalf("deleted 列表 %d 行 err=%v", len(gone), err)
	}
	if gone[0].DeletedAt == nil || gone[0].DeletedByEmail == nil || *gone[0].DeletedByEmail != e.users.emails[admin] {
		t.Fatalf("删除人与时间 %+v", gone[0])
	}

	u2 := newUser(t, e, ctx)
	if _, err := e.svc.Reserve(ctx, code, target(u2, "10.00"), newOrder(t, e, ctx, u2)); !IsRejection(err) {
		t.Fatalf("已删除的券还能用：%v", err)
	}
	if err := e.svc.SetStatus(actx, id, StatusActive); errCode(err) != "not_found" {
		t.Fatalf("启用已删除的券 %v，期望 not_found", err)
	}
	if _, err := e.svc.DeleteCoupon(actx, id); !errors.Is(err, ErrCouponDeleted) {
		t.Fatalf("再删 %v", err)
	}
	if _, err := e.svc.PreviewDelete(actx, id); !errors.Is(err, ErrCouponDeleted) {
		t.Fatalf("再预检 %v", err)
	}
	if _, _, err := e.svc.CreateCoupon(actx, code, fixedSpec("1.00")); !errors.Is(err, ErrCodeExists) {
		t.Fatalf("软删的券码被重用：%v", err)
	}
}
