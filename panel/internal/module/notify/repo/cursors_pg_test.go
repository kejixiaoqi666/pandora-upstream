package repo

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

func TestSetScanCursorMonotonic(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	r := New(d)

	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)
	idLow := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	idHigh := uuid.MustParse("ffffffff-ffff-ffff-ffff-ffffffffffff")

	if err := r.SetScanCursor(ctx, "order_paid", ScanCursor{At: t2, ID: idHigh}); err != nil {
		t.Fatalf("seed cursor: %v", err)
	}
	// 更早的时间戳不得把游标回拨
	if err := r.SetScanCursor(ctx, "order_paid", ScanCursor{At: t1, ID: idHigh}); err != nil {
		t.Fatalf("older at write: %v", err)
	}
	// 相同时间戳但更小的 ID 也不得回拨
	if err := r.SetScanCursor(ctx, "order_paid", ScanCursor{At: t2, ID: idLow}); err != nil {
		t.Fatalf("same at lower id write: %v", err)
	}
	got, ok, err := r.ScanCursor(ctx, "order_paid")
	if err != nil || !ok {
		t.Fatalf("ScanCursor: ok=%v err=%v", ok, err)
	}
	if !got.At.Equal(t2) || got.ID != idHigh {
		t.Fatalf("cursor regressed: got (%v, %s), want (%v, %s)", got.At, got.ID, t2, idHigh)
	}

	// 更大的时间戳应正常前移
	t3 := t2.Add(time.Minute)
	if err := r.SetScanCursor(ctx, "order_paid", ScanCursor{At: t3, ID: idLow}); err != nil {
		t.Fatalf("advance cursor: %v", err)
	}
	got, ok, err = r.ScanCursor(ctx, "order_paid")
	if err != nil || !ok {
		t.Fatalf("ScanCursor after advance: ok=%v err=%v", ok, err)
	}
	if !got.At.Equal(t3) || got.ID != idLow {
		t.Fatalf("cursor did not advance: got (%v, %s), want (%v, %s)", got.At, got.ID, t3, idLow)
	}
}
