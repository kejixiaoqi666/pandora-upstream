package service

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// UserIDsByPaid 按实付合计（已付、已履约订单的 payable_amount 之和）圈用户：区间含 0 时给「区间外」名单让调用方排除。
func TestUserIDsByPaidPG(t *testing.T) {
	e, ctx := newEnv(t)
	u := []uuid.UUID{e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx)}

	insert := func(uid uuid.UUID, status string, total, payable decimal.Decimal) {
		paid := decimal.Zero
		if status == "paid" || status == "fulfilled" {
			paid = total // 库约束：已付单的 paid_amount 等于 total_amount
		}
		now := time.Now().UTC()
		var paidAt, fulfilledAt *time.Time
		if status == "paid" || status == "fulfilled" {
			paidAt = &now
		}
		if status == "fulfilled" {
			fulfilledAt = &now
		}
		e.mustExec(t, ctx, `
			INSERT INTO orders (order_no, user_id, kind, status, subtotal_amount, total_amount, payable_amount, paid_amount,
			                    expires_at, paid_at, fulfilled_at, created_at, updated_at)
			VALUES (?, ?, 'topup', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			fmt.Sprintf("TOPUP%s", strings.ToUpper(randHex(12))), uid, status,
			total, total, payable, paid, now.Add(30*time.Minute), paidAt, fulfilledAt, now, now)
	}
	// u0：paid 10.50 + fulfilled 35.25 = 45.75，另有一笔待付 99（不算）
	insert(u[0], "paid", dec("10.50"), dec("10.50"))
	insert(u[0], "fulfilled", dec("35.25"), dec("35.25"))
	insert(u[0], "pending_payment", dec("99"), dec("99"))
	// u1：只有待付，实付 0
	insert(u[1], "pending_payment", dec("20"), dec("20"))
	// u2：没有订单
	// u3：100
	insert(u[3], "fulfilled", dec("100"), dec("100"))
	// u4：全额用余额买一单：订单总额 10、应付 0，paid_amount 是 10，但实付按 payable_amount 算是 0
	planID, _, priceID := e.mkPlan(t, ctx, 1000, "month")
	e.giveBalance(t, ctx, u[4], 1000)
	if c := e.buyNew(t, ctx, u[4], planID, priceID, Checkout{UseBalance: dec("10")}); c.Status != StatusFulfilled {
		t.Fatalf("余额单状态 %s", c.Status)
	}

	// effective 把端口结果换算成「在 u 里命中的人」（排序后的下标串），测试库里别的人不管
	effective := func(lo, hi *decimal.Decimal) string {
		t.Helper()
		ids, exclude, err := e.svc.UserIDsByPaid(ctx, lo, hi)
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for i, id := range u {
			if slices.Contains(ids, id) != exclude {
				got = append(got, i)
			}
		}
		return fmt.Sprint(got)
	}
	d := func(s string) *decimal.Decimal { v := dec(s); return &v }

	for _, c := range []struct {
		name   string
		lo, hi *decimal.Decimal
		want   string
	}{
		{"不少于 10", d("10"), nil, "[0 3]"},
		{"不少于 45.75（含边界）", d("45.75"), nil, "[0 3]"},
		{"不少于 45.76", d("45.76"), nil, "[3]"},
		{"不多于 50（区间含 0，没订单的在内）", nil, d("50"), "[0 1 2 4]"},
		{"45.75 到 45.75", d("45.75"), d("45.75"), "[0]"},
		{"恰好 0（待付、没订单、余额抵扣都是 0）", d("0"), d("0"), "[1 2 4]"},
		{"不少于 0 等于不限", d("0"), nil, "[0 1 2 3 4]"},
		{"超过所有人", d("1000"), nil, "[]"},
		{"不限", nil, nil, "[0 1 2 3 4]"},
	} {
		if got := effective(c.lo, c.hi); got != c.want {
			t.Fatalf("%s：命中 %s，期望 %s", c.name, got, c.want)
		}
	}
}
