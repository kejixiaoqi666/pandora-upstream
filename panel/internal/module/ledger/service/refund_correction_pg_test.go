package service

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCorrectRecoveredRefundPG(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	other := e.mkUser(t, ctx)
	refund, err := e.svc.Post(ctx, Posting{Kind: KindPlanChangeRefund, SourceType: SourceOrder, SourceID: uuid.New(), Legs: []Leg{
		{Account: PlatformAccount(PlatformRevenue, RefMain), Direction: Debit, Amount: dec("12.34")},
		{Account: UserAccount(UserBalance, user), Direction: Credit, Amount: dec("12.34")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := e.svc.adjustBalance(ctx, Adjustment{UserID: user, Amount: dec("-12.34")}, "测试错误退款扣回")
	if err != nil {
		t.Fatal(err)
	}
	wrongRefund, err := e.svc.Post(ctx, Posting{Kind: KindPlanChangeRefund, SourceType: SourceOrder, SourceID: uuid.New(), Legs: []Leg{
		{Account: PlatformAccount(PlatformRevenue, RefMain), Direction: Debit, Amount: dec("12.34")},
		{Account: UserAccount(UserBalance, other), Direction: Credit, Amount: dec("12.34")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CorrectRecoveredRefund(ctx, wrongRefund, recovered.TxnID, true); !errors.Is(err, ErrInvalidPosting) {
		t.Fatalf("跨用户应拒绝: %v", err)
	}
	if _, err := e.svc.CorrectRecoveredRefund(ctx, refund, recovered.TxnID, false); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := e.row(ctx, `SELECT count(*) FROM ledger_transactions WHERE source_type='refund_correction'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("预览写入: %d %v", count, err)
	}
	amount, err := e.svc.CorrectRecoveredRefund(ctx, refund, recovered.TxnID, true)
	if err != nil || !amount.Equal(dec("12.34")) {
		t.Fatalf("补偿: %s %v", amount, err)
	}
	if _, err := e.svc.CorrectRecoveredRefund(ctx, wrongRefund, recovered.TxnID, true); !errors.Is(err, ErrDuplicatePosting) {
		t.Fatalf("扣回交易不可复用: %v", err)
	}
	if !e.balanceOf(t, ctx, user).IsZero() {
		t.Fatal("用户余额改变")
	}
	if _, err := e.svc.CorrectRecoveredRefund(ctx, refund, recovered.TxnID, true); !errors.Is(err, ErrDuplicatePosting) {
		t.Fatalf("重复未拒绝: %v", err)
	}
	// 补偿与退款同一天时净额仅剩另一个用户的原退款。
	now := time.Now().UTC()
	rows, err := e.svc.RevenueByDay(ctx, now.Add(-24*time.Hour), now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	net := dec("0")
	for _, row := range rows {
		net = net.Add(row.Credit).Sub(row.Debit)
	}
	if !net.Equal(dec("-12.34")) {
		t.Fatalf("收入净额 %s", net)
	}
	drift, err := e.svc.CheckDrift(ctx)
	if err != nil || drift.Count != 0 {
		t.Fatalf("漂移 %+v %v", drift, err)
	}
}
