package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// 迟到款自动重买出错或记不上（写了一半）时只撤回重买那一段：转入余额留着、入账照常成功、通知照发。
func TestRepurchaseFailureKeepsBalance(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(ctx context.Context, e *env, in LateRepurchase) (LateRepurchased, error)
	}{
		{"出错", func(ctx context.Context, e *env, in LateRepurchase) (LateRepurchased, error) {
			// 先写点东西再出错：保存点要把它撤掉
			if err := e.exec(ctx, `UPDATE late_payment_cases SET resolution_reason = '桩写过的原因' WHERE order_id = ?`, in.OrderID); err != nil {
				return LateRepurchased{}, err
			}
			return LateRepurchased{}, errors.New("桩：重买出错")
		}},
		{"新单不存在", func(context.Context, *env, LateRepurchase) (LateRepurchased, error) {
			// 外键失败：语句出错后保存点照样能把事务救回来
			return LateRepurchased{OrderID: uuid.Must(uuid.NewV7()), OrderNo: "AO-none"}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			e.settler.mu.Lock()
			e.settler.repurchase = func(ctx context.Context, in LateRepurchase) (LateRepurchased, error) { return tc.fn(ctx, e, in) }
			e.settler.mu.Unlock()
			user, orderID := releasedWebhook(t, e, ctx, NotPayable(CaseReleasedOrder, "cancelled"))

			var lstatus, reason string
			var rid *uuid.UUID
			if err := e.row(ctx, `SELECT status, resolution_reason, repurchase_order_id FROM late_payment_cases WHERE order_id = ?`, orderID).
				Scan(&lstatus, &reason, &rid); err != nil {
				t.Fatal(err)
			}
			if lstatus != string(LateApplied) || reason != releasedApplyReason || rid != nil {
				t.Fatalf("案 status=%s reason=%q repurchase=%v", lstatus, reason, rid)
			}
			if !e.accountBalance(t, ctx, ledgersvc.UserAccount(ledgersvc.UserBalance, user)).Equal(dec("9.90")) {
				t.Fatal("钱应留在余额")
			}
			got, err := e.svc.LateAppliedForNotify(ctx, time.Time{}, uuid.Nil, 1000)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, c := range got {
				found = found || c.UserID == user
			}
			if !found {
				t.Fatal("没重买时应照发「已转入余额」通知")
			}
		})
	}
}

// 重买那一段登记的提交后函数（实时推送、节点名单通知、入队）跟着保存点走：重买回滚了就不执行，重买成了照常执行。
// 用真提交的环境，提交后函数才会真的跑。
func TestRepurchaseAfterCommitFollowsSavepoint(t *testing.T) {
	for _, tc := range []struct {
		name    string
		success bool
	}{{"回滚时丢弃", false}, {"成了照常执行", true}} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx := newCommitEnv(t)
			var ran atomic.Bool
			e.settler.mu.Lock()
			e.settler.repurchase = func(ctx context.Context, in LateRepurchase) (LateRepurchased, error) {
				tx.AfterCommit(ctx, "test:repurchase-probe", func(context.Context) { ran.Store(true) })
				if !tc.success {
					// 新单不存在：记案的外键失败，重买整段回滚
					return LateRepurchased{OrderID: uuid.Must(uuid.NewV7()), OrderNo: "AO-none"}, nil
				}
				id, no := e.mkOrder(t, ctx, in.UserID)
				return LateRepurchased{OrderID: id, OrderNo: no}, nil
			}
			e.settler.mu.Unlock()
			user, orderID := releasedWebhook(t, e, ctx, NotPayable(CaseReleasedOrder, "cancelled"))

			if ran.Load() != tc.success {
				t.Fatalf("提交后函数执行了 %v，期望 %v", ran.Load(), tc.success)
			}
			var rid *uuid.UUID
			if err := e.row(ctx, `SELECT repurchase_order_id FROM late_payment_cases WHERE order_id = ?`, orderID).Scan(&rid); err != nil {
				t.Fatal(err)
			}
			if (rid != nil) != tc.success {
				t.Fatalf("案上的新单 %v", rid)
			}
			if !e.accountBalance(t, ctx, ledgersvc.UserAccount(ledgersvc.UserBalance, user)).Equal(dec("9.90")) {
				t.Fatal("迟到款应已转入余额")
			}
		})
	}
}
