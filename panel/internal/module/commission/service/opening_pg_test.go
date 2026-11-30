package service

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
)

// 期初佣金的存量（迁入工具 2026-11-13 已删，线上还有迁进来的期初佣金）：可用佣金口径加上它，能像别的可提现佣金一样转回余额。
// 照迁入时的样子造数据：一笔 commission_opening 分录（借 用户余额 / 贷 可提现佣金）加一行 commission_openings。
func TestOpeningCountsAsAvailable(t *testing.T) {
	e, ctx := newEnv(t)
	user := newUser(t, e, ctx)
	// 先给余额 30（模拟迁入时旧系统余额与佣金一起并进余额）
	if _, err := e.ledger.Post(ctx, ledgersvc.Posting{
		Kind: ledgersvc.KindGiftCardBalance, SourceType: "gift_card_code", SourceID: uuid.New(), Memo: "测试：迁入余额",
		Legs: []ledgersvc.Leg{
			{Account: ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefMain), Direction: ledgersvc.Debit, Amount: dec2("30.00")},
			{Account: ledgersvc.UserAccount(ledgersvc.UserBalance, user), Direction: ledgersvc.Credit, Amount: dec2("30.00")},
		},
	}); err != nil {
		t.Fatal(err)
	}
	openingID := uuid.New()
	txnID, err := e.ledger.Post(ctx, ledgersvc.Posting{
		Kind: ledgersvc.KindCommissionOpening, SourceType: "commission_opening", SourceID: openingID, Memo: "测试：迁入的邀请佣金",
		Legs: []ledgersvc.Leg{
			{Account: ledgersvc.UserAccount(ledgersvc.UserBalance, user), Direction: ledgersvc.Debit, Amount: dec2("12.50")},
			{Account: ledgersvc.UserAccount(ledgersvc.UserCommissionAvailable, user), Direction: ledgersvc.Credit, Amount: dec2("12.50")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `INSERT INTO commission_openings (id, user_id, amount, source, ledger_txn_id) VALUES (?, ?, 12.50, 'xboard', ?)`, openingID, user, txnID); err != nil {
		t.Fatal(err)
	}

	mc, err := e.svc.MyCommission(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if !mc.Summary.Available.Equal(dec2("12.50")) || !mc.Summary.TotalEarned.Equal(dec2("12.50")) {
		t.Fatalf("汇总 available=%s total=%s", mc.Summary.Available, mc.Summary.TotalEarned)
	}

	// 可以像别的可提现佣金一样转回余额，转光后不能再转
	uctx := userCtx(ctx, user)
	if _, err := e.svc.TransferToBalance(uctx, user, dec2("12.50")); err != nil {
		t.Fatalf("转回余额: %v", err)
	}
	if _, err := e.svc.TransferToBalance(uctx, user, dec2("0.01")); !errors.Is(err, ErrTransferInsufficient) {
		t.Fatalf("转光后再转应拒绝: %v", err)
	}
	if bal := accountBalance(t, e, ctx, user, ledgersvc.UserBalance); !bal.Equal(dec2("30.00")) {
		t.Fatalf("转回后余额 %s", bal)
	}
}
