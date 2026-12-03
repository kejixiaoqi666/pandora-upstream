package service

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func TestAdjustCredit(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.mkUser(t, ctx)
	user := e.mkUser(t, ctx)
	ctx = asAdmin(ctx, admin)
	reason := "补偿线路故障"
	susp := PlatformAccount(Suspense, RefManualAdjust)
	// suspense/manual_adjust 是全库共用的平台科目，只核对本用例带来的变化
	suspBefore := e.accountBalance(t, ctx, susp)

	res, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: user,
		Amount: dec("12.50"),
		Reason: reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Balance.Equal(dec("12.50")) || res.TxnID == uuid.Nil {
		t.Fatalf("结果不对: %+v", res)
	}
	if !e.balanceOf(t, ctx, user).Equal(dec("12.50")) {
		t.Fatalf("用户余额应为 12.50")
	}
	if got := e.accountBalance(t, ctx, susp).Sub(suspBefore); !got.Equal(dec("12.50")) {
		t.Fatalf("suspense/manual_adjust 应增加 12.50，得 %s", got)
	}

	var kind, memo, actorKind, sourceType string
	var sourceID sql.NullString
	if err := e.row(ctx, `
SELECT kind, memo, actor_kind, COALESCE(source_type, ''), source_id::text
FROM ledger_transactions WHERE id = ?`, res.TxnID).Scan(&kind, &memo, &actorKind, &sourceType, &sourceID); err != nil {
		t.Fatal(err)
	}
	if kind != string(KindBalanceAdjusted) || memo != reason || actorKind != "admin" || sourceType != SourceUser || !sourceID.Valid || sourceID.String != user.String() {
		t.Fatalf("交易元数据不对: kind=%s memo=%s actor=%s source=%s/%v", kind, memo, actorKind, sourceType, sourceID)
	}

	var auditN int64
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = 'balance.adjusted' AND resource_id = ?`, user).Scan(&auditN); err != nil {
		t.Fatal(err)
	}
	if auditN != 1 {
		t.Fatalf("审计应为 1 条，得 %d", auditN)
	}
	e.assertNoDrift(t, ctx)
}

func TestAdjustDebit(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.mkUser(t, ctx)
	user := e.mkUser(t, ctx)
	ctx = asAdmin(ctx, admin)

	if _, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: user, Amount: dec("10.00"), Reason: "先加十个字原因",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: user, Amount: dec("-4.00"), Reason: "再减四个字原因",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Balance.Equal(dec("6.00")) {
		t.Fatalf("余额应为 6，得 %s", res.Balance)
	}
	e.assertNoDrift(t, ctx)
}

func TestAdjustOverdraft(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.mkUser(t, ctx)
	user := e.mkUser(t, ctx)
	ctx = asAdmin(ctx, admin)

	if _, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: user, Amount: dec("3.00"), Reason: "初始加三个字",
	}); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: user, Amount: dec("-5.00"), Reason: "扣减五个字原因",
	})
	if codeOf(err) != errs.Conflict {
		t.Fatalf("code 应为 conflict，得 %s %v", codeOf(err), err)
	}
	if errs.As(err).Message != "余额不足，无法扣减这么多" {
		t.Fatalf("文案不对: %q", errs.As(err).Message)
	}
	if !e.balanceOf(t, ctx, user).Equal(dec("3.00")) {
		t.Fatalf("余额应仍为 3")
	}
	var auditN int64
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = 'balance.adjusted' AND resource_id = ?`, user).Scan(&auditN); err != nil {
		t.Fatal(err)
	}
	// 只有前面成功的那笔 +3 写了审计；失败的扣减不写（随事务回滚）
	if auditN != 1 {
		t.Fatalf("审计应只有成功调账的 1 条，得 %d", auditN)
	}
}

func TestAdjustValidation(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.mkUser(t, ctx)
	user := e.mkUser(t, ctx)
	ctx = asAdmin(ctx, admin)

	_, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: user, Amount: decimal.Zero, Reason: "原因够五个字",
	})
	if codeOf(err) != errs.ValidationFailed {
		t.Fatalf("金额 0: code=%s err=%v", codeOf(err), err)
	}

	_, err = e.svc.AdjustBalance(ctx, Adjustment{
		UserID: user, Amount: dec("1.00"), Reason: "太短",
	})
	if codeOf(err) != errs.ValidationFailed {
		t.Fatalf("原因太短: code=%s", codeOf(err))
	}
	pe := errs.As(err)
	if pe.Fields == nil || pe.Fields["reason"] == "" {
		t.Fatalf("应有 reason 字段错误: %v", pe.Fields)
	}
}

func TestAdjustAuth(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	adj := Adjustment{UserID: user, Amount: dec("1.00"), Reason: "权限测试五个字"}

	_, err := e.svc.AdjustBalance(ctx, adj)
	if codeOf(err) != errs.Unauthorized {
		t.Fatalf("无主体应 unauthorized，得 %s %v", codeOf(err), err)
	}

	_, err = e.svc.AdjustBalance(asUser(ctx, user), adj)
	if codeOf(err) != errs.Forbidden {
		t.Fatalf("用户端主体应 forbidden，得 %s %v", codeOf(err), err)
	}
}

func TestAdjustUnknownUser(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.mkUser(t, ctx)
	ctx = asAdmin(ctx, admin)
	ghost := uuid.New()

	_, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: ghost, Amount: dec("1.00"), Reason: "不存在用户五个",
	})
	if !errors.Is(err, ErrUserNotFound) && codeOf(err) != errs.NotFound {
		t.Fatalf("期望 not_found，得 %s %v", codeOf(err), err)
	}
}

// 已注销的账号：加钱 409、不记账；扣减照常成功并记账（线下退款后冲平余额）。
func TestAdjustDeletedUser(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.mkUser(t, ctx)
	ctx = asAdmin(ctx, admin)
	gone := e.mkUser(t, ctx)
	if _, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: gone, Amount: dec("8.00"), Reason: "注销前留下的余额",
	}); err != nil {
		t.Fatal(err)
	}
	e.accounts.deleted[gone] = true

	_, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: gone, Amount: dec("5.00"), Reason: "给已注销账号加钱",
	})
	if codeOf(err) != errs.Conflict {
		t.Fatalf("加钱期望 conflict，得 %s %v", codeOf(err), err)
	}
	var n int64
	if err := e.row(ctx, `SELECT count(*) FROM ledger_transactions WHERE source_id = ?`, gone).Scan(&n); err != nil || n != 1 {
		t.Fatalf("加钱不该记账：n=%d err=%v", n, err)
	}

	res, err := e.svc.AdjustBalance(ctx, Adjustment{
		UserID: gone, Amount: dec("-8.00"), Reason: "线下已退款，冲平余额",
	})
	if err != nil {
		t.Fatalf("扣减应成功：%v", err)
	}
	if !res.Balance.IsZero() {
		t.Fatalf("冲平后余额 %s，期望 0", res.Balance)
	}
	if err := e.row(ctx, `SELECT count(*) FROM ledger_transactions WHERE source_id = ?`, gone).Scan(&n); err != nil || n != 2 {
		t.Fatalf("扣减应记账：n=%d err=%v", n, err)
	}

	bare := &Service{}
	if got := bare.MissingPorts(); len(got) != 1 || got[0] != "AccountStates" {
		t.Fatalf("MissingPorts %v", got)
	}
}
