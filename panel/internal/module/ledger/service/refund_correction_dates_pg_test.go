package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRefundCorrectionOriginalDayPG(t *testing.T) {
	e, ctx := newEnv(t)
	revenue := ensurePlatformAccount(t, e, ctx, "platform_revenue", "main")
	suspense := ensurePlatformAccount(t, e, ctx, "suspense", "manual_adjust")
	var original uuid.UUID
	if err := e.row(ctx, `INSERT INTO ledger_transactions(kind,actor_kind,occurred_at) VALUES ('plan_change_refund','system','2026-03-01 16:30:00+00') RETURNING id`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	for _, leg := range []struct {
		account   uuid.UUID
		direction string
	}{{revenue, "debit"}, {suspense, "credit"}} {
		if err := e.exec(ctx, `INSERT INTO ledger_entries(transaction_id,account_id,direction,amount) VALUES (?,?,?,12.34)`, original, leg.account, leg.direction); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.svc.postChecked(ctx, Posting{Kind: KindBalanceAdjusted, SourceType: "refund_correction", SourceID: original, Memo: "日期归属回归测试", Legs: []Leg{
		{Account: PlatformAccount(Suspense, RefManualAdjust), Direction: Debit, Amount: dec("12.34")},
		{Account: PlatformAccount(PlatformRevenue, RefMain), Direction: Credit, Amount: dec("12.34")},
	}}); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 3, 2, 0, 0, 0, 0, loc)
	rows, err := e.svc.RevenueByDay(ctx, from, from.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].Credit.Equal(dec("12.34")) || !rows[0].Debit.Equal(dec("12.34")) {
		t.Fatalf("应归原日且净额为零: %+v", rows)
	}
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	rows, err = e.svc.RevenueByDay(ctx, today, today.AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("补偿不应虚增今天收入: %+v", rows)
	}
}
