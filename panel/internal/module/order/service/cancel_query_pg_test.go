package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// fakeEpayQuery 起一个假易支付查单服务：mode 0 = 未付，1 = 已付（10.00 元），2 = 服务故障（500）。
func fakeEpayQuery(t *testing.T, mode *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 2 {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		otn := r.URL.Query().Get("out_trade_no")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 1, "trade_no": "EP-" + otn, "out_trade_no": otn,
			"type": "alipay", "money": "10.00", "status": int(mode.Load()),
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPayReplaceHistory(t *testing.T) {
	for _, scenario := range []string{"refresh", "history"} {
		t.Run(scenario, func(t *testing.T) {
			e, ctx := newCommitEnv(t)
			var old, current atomic.Int32
			a, b, c := payCode(), payCode(), payCode()
			e.mkEpayProvider(t, ctx, a, fakeEpayQuery(t, &old).URL)
			e.mkEpayProvider(t, ctx, b, fakeEpayQuery(t, &current).URL)
			e.mkPayProvider(t, ctx, c)
			user := e.mkUser(t, ctx)
			plan, _, price := e.mkPlan(t, ctx, 1000, "month")
			order := e.buyNew(t, ctx, user, plan, price, Checkout{}).OrderID
			total := int64(1000)
			in := PayInput{OrderID: order, Provider: a, ExpectedTotalCents: &total}
			first, err := e.svc.Pay(asUser(ctx, user), in)
			if err != nil {
				t.Fatal(err)
			}
			in.Provider, in.ReplaceIntentID = b, first.IntentID
			second, err := e.svc.Pay(asUser(ctx, user), in)
			if err != nil {
				t.Fatal(err)
			}
			in.Provider, in.ReplaceIntentID = a, uuid.Nil
			if scenario == "history" {
				old.Store(2)
				in.Provider, in.ReplaceIntentID = c, second.IntentID
			}
			if _, err = e.svc.Pay(asUser(ctx, user), in); codeOf(err) != errs.PaymentUnverified {
				t.Fatalf("不应创建第三笔：%v", err)
			}
			if e.count(t, ctx, `SELECT count(*) FROM payment_intents WHERE id=? AND status='requires_action'`, second.IntentID) != 1 {
				t.Fatal("原付款被替换")
			}
			old.Store(1)
			if _, err = e.svc.Query(asUser(ctx, user), order); err != nil {
				t.Fatal(err)
			}
			if e.txnCount(t, ctx, ledgersvc.KindOrderPaid, order) != 1 {
				t.Fatal("迟到款未正确入账")
			}
			e.assertNoDrift(t, ctx)
		})
	}
}

func TestPayReplaceVerifiesOriginal(t *testing.T) {
	for name, status := range map[string]int32{"unpaid": 0, "paid": 1, "down": 2, "unknown": 3} {
		t.Run(name, func(t *testing.T) {
			e, ctx := newEnv(t)
			var mode atomic.Int32
			mode.Store(status)
			a, b := payCode(), payCode()
			e.mkEpayProvider(t, ctx, a, fakeEpayQuery(t, &mode).URL)
			e.mkPayProvider(t, ctx, b)
			user := e.mkUser(t, ctx)
			plan, _, price := e.mkPlan(t, ctx, 1000, "month")
			order := e.buyNew(t, ctx, user, plan, price, Checkout{}).OrderID
			total := int64(1000)
			in := PayInput{OrderID: order, Provider: a, ExpectedTotalCents: &total}
			first, err := e.svc.Pay(asUser(ctx, user), in)
			if err != nil {
				t.Fatal(err)
			}
			in.Provider, in.ReplaceIntentID = b, first.IntentID
			if status == 2 {
				// 订单列表重进时可能抽中另一个同名渠道，浏览器没有上一次的付款编号。
				in.ReplaceIntentID = uuid.Nil
			}
			second, err := e.svc.Pay(asUser(ctx, user), in)
			var wantIntents, wantPaid int64 = 1, 0
			switch status {
			case 0:
				wantIntents = 2
				if err != nil || second.IntentID == first.IntentID {
					t.Fatalf("未付款应能切换：%v", err)
				}
			case 1:
				wantPaid = 1
				if !errors.Is(err, ErrNotPayable) || e.order(t, ctx, order).Status != StatusFulfilled {
					t.Fatalf("已付款应补记并停止：%v", err)
				}
			default:
				if codeOf(err) != errs.PaymentUnverified {
					t.Fatalf("不能确认时应拒绝：%v", err)
				}
			}
			if n := e.count(t, ctx, `SELECT count(*) FROM payment_intents WHERE order_id=?`, order); n != wantIntents {
				t.Fatalf("支付意图数 %d", n)
			}
			if n := e.txnCount(t, ctx, ledgersvc.KindOrderPaid, order); n != wantPaid {
				t.Fatalf("入账笔数 %d", n)
			}
			e.assertNoDrift(t, ctx)
		})
	}
}

// 用户取消前先向渠道查一次：渠道已收款（回调丢了或还没到）→ 按已付结清，取消被拒；订单不会被取消，也不会变成迟到付款。
func TestCancelChecksChannelFirstPaid(t *testing.T) {
	e, ctx := newEnv(t)
	var mode atomic.Int32
	srv := fakeEpayQuery(t, &mode)
	code := payCode()
	e.mkEpayProvider(t, ctx, code, srv.URL)
	user := e.mkUser(t, ctx)
	planID, _, priceID := e.mkPlan(t, ctx, 1000, "month")
	c := e.buyNew(t, ctx, user, planID, priceID, Checkout{})
	if _, err := e.svc.Pay(asUser(ctx, user), PayInput{OrderID: c.OrderID, Provider: code}); err != nil {
		t.Fatal(err)
	}

	mode.Store(1)
	_, err := e.svc.Cancel(asUser(ctx, user), CancelInput{OrderID: c.OrderID})
	if !errors.Is(err, ErrAlreadyPaid) {
		t.Fatalf("渠道已收款时取消应被拒（订单已支付），得到 %v", err)
	}
	if st := e.order(t, ctx, c.OrderID).Status; st != StatusFulfilled {
		t.Fatalf("订单应已按已付履约，得到 %s", st)
	}
	if n := e.txnCount(t, ctx, ledgersvc.KindOrderPaid, c.OrderID); n != 1 {
		t.Fatalf("order_paid %d 笔", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM late_payment_cases WHERE order_id = ?`, c.OrderID); n != 0 {
		t.Fatalf("不应产生迟到付款案，得到 %d 个", n)
	}
	e.assertNoDrift(t, ctx)
}

// 渠道说没付，或渠道查询出故障：照常取消（查单只是多一道保险，不能让用户取消不了单）。
func TestCancelProceedsWhenChannelUnpaidOrDown(t *testing.T) {
	for name, m := range map[string]int32{"unpaid": 0, "channel_down": 2} {
		t.Run(name, func(t *testing.T) {
			e, ctx := newEnv(t)
			var mode atomic.Int32
			mode.Store(m)
			srv := fakeEpayQuery(t, &mode)
			code := payCode()
			e.mkEpayProvider(t, ctx, code, srv.URL)
			user := e.mkUser(t, ctx)
			planID, _, priceID := e.mkPlan(t, ctx, 1000, "month")
			c := e.buyNew(t, ctx, user, planID, priceID, Checkout{})
			if _, err := e.svc.Pay(asUser(ctx, user), PayInput{OrderID: c.OrderID, Provider: code}); err != nil {
				t.Fatal(err)
			}
			res, err := e.svc.Cancel(asUser(ctx, user), CancelInput{OrderID: c.OrderID})
			if err != nil || res.AlreadyTerminal {
				t.Fatalf("应正常取消: %+v %v", res, err)
			}
			if st := e.order(t, ctx, c.OrderID).Status; st != StatusCancelled {
				t.Fatalf("订单 %s", st)
			}
		})
	}
}

// 没发起过支付的单：直接取消，不查渠道。
func TestCancelWithoutPaymentAttempt(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	planID, _, priceID := e.mkPlan(t, ctx, 1000, "month")
	c := e.buyNew(t, ctx, user, planID, priceID, Checkout{})
	if _, err := e.svc.Cancel(asUser(ctx, user), CancelInput{OrderID: c.OrderID}); err != nil {
		t.Fatal(err)
	}
	if st := e.order(t, ctx, c.OrderID).Status; st != StatusCancelled {
		t.Fatalf("订单 %s", st)
	}
}
