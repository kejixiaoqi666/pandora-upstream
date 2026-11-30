package app

import (
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 「渠道已退款」（真实路径 B2 的接口部分）：同一张单收到两笔不同的渠道收款，第二笔进挂账（excess_capture）；
// 管理员经后台真接口在挂账列表里看到它，原因太短 422，正确原因标记后案变 refunded、记一笔冲销、写审计、用户余额不动，
// 再标一次 409。浏览器点按钮的那一段见 panel/tests/money_paths/refund_click.sh。
func TestLateRefundRealPath(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, moneyPathTables...)
	gw := newFakeGateway(t)
	code := s.epayProvider(gw.srv.URL)
	planID, priceID := s.plan(1200)
	_, adminTok := s.admin()
	_, tok := s.user()

	orderID, outTradeNo := s.buyAndPay(tok, planID, priceID, code)
	for _, ref := range []string{"EP-A", "EP-B"} {
		if st, body := s.epayCallback(code, ref, outTradeNo, 1200); st != http.StatusOK || body != "success" {
			t.Fatalf("回调 %s：%d %s", ref, st, body)
		}
	}

	st, body := s.api(s.adm, adminTok, http.MethodGet, "/v1/late-payments?status=suspense", "")
	if st != http.StatusOK {
		t.Fatalf("挂账列表 %d %s", st, body)
	}
	list := decode[struct {
		Cases []struct {
			ID       string `json:"id"`
			CaseKind string `json:"case_kind"`
			Amount   int64  `json:"amount"`
		} `json:"cases"`
	}](t, body)
	if len(list.Cases) != 1 || list.Cases[0].CaseKind != "excess_capture" || list.Cases[0].Amount != 1200 {
		t.Fatalf("挂账列表应有一条 12 元的 excess_capture：%s", body)
	}
	caseID := list.Cases[0].ID
	path := "/v1/late-payments/" + caseID + "/mark-refunded"

	if st, body := s.api(s.adm, adminTok, http.MethodPost, path, `{"reason":"短"}`); st != http.StatusUnprocessableEntity {
		t.Fatalf("原因太短应 422，得到 %d %s", st, body)
	}
	if st, body := s.api(s.adm, adminTok, http.MethodPost, path, `{"reason":"用户重复付款，已在渠道后台全额原路退款"}`); st != http.StatusOK {
		t.Fatalf("标记已退款 %d %s", st, body)
	}
	var status, reason string
	s.scan(`SELECT status, resolution_reason FROM late_payment_cases WHERE id = ?`, []any{caseID}, &status, &reason)
	if status != "refunded" || reason != "用户重复付款，已在渠道后台全额原路退款" {
		t.Fatalf("案应为 refunded、原因照存：%s / %s", status, reason)
	}
	if n := s.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'late_payment_refunded'`); n != 1 {
		t.Fatalf("late_payment_refunded %d 笔", n)
	}
	if n := s.count(`SELECT count(*) FROM audit_events WHERE action = 'late_payment.refunded' AND resource_id = ?`, caseID); n != 1 {
		t.Fatalf("审计 late_payment.refunded %d 条", n)
	}
	if n := s.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'late_payment_applied'`); n != 0 {
		t.Fatal("标记已退款不应转入余额")
	}
	if st, body := s.api(s.pub, tok, http.MethodGet, "/v1/me/balance", ""); st != http.StatusOK ||
		decode[struct {
			Balance int64 `json:"balance"`
		}](t, body).Balance != 0 {
		t.Fatalf("用户余额应不动：%d %s", st, body)
	}
	var orderStatus string
	s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &orderStatus)
	if orderStatus != "fulfilled" {
		t.Fatalf("原订单仍是已履约，得到 %s", orderStatus)
	}
	s.assertLedgerBalanced()

	if st, body := s.api(s.adm, adminTok, http.MethodPost, path, `{"reason":"再标记一次不应成功"}`); st != http.StatusConflict {
		t.Fatalf("重复标记应 409，得到 %d %s", st, body)
	}
}

// 取消前查渠道（真实路径 B3）：用户端真接口取消，查单打到本地假网关。
//   - 渠道已收款：取消回 409，订单按已付履约，不产生迟到付款案；
//   - 渠道卡住不回：约 6 秒后放弃查询，照常取消；
//   - 没发起过支付：不查渠道，直接取消。
func TestCancelChannelCheckRealPath(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, moneyPathTables...)
	gw := newFakeGateway(t)
	code := s.epayProvider(gw.srv.URL)
	planID, priceID := s.plan(1000)
	_, tok := s.user()
	statusOf := func(id string) string {
		t.Helper()
		var st string
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{id}, &st)
		return st
	}

	// —— 渠道已收款 ——
	{
		orderID, _ := s.buyAndPay(tok, planID, priceID, code)
		gw.mode.Store(gwPaid)
		gw.queries.Store(0)
		st, body := s.api(s.pub, tok, http.MethodPost, "/v1/orders/"+orderID.String()+"/cancel", "")
		if st != http.StatusConflict {
			t.Fatalf("渠道已收款时取消应 409，得到 %d %s", st, body)
		}
		if got := statusOf(orderID.String()); got != "fulfilled" {
			t.Fatalf("订单应按已付履约，得到 %s", got)
		}
		if gw.queries.Load() != 1 {
			t.Fatalf("应查一次单，查了 %d 次", gw.queries.Load())
		}
		if n := s.count(`SELECT count(*) FROM late_payment_cases WHERE order_id = ?`, orderID); n != 0 {
			t.Fatalf("不应产生迟到付款案，得到 %d", n)
		}
		s.assertLedgerBalanced()
	}

	// —— 渠道超时降级 ——
	{
		// 上一个子用例开了一份订阅；新开一份不受份数上限影响（缺省不限）
		orderID, _ := s.buyAndPay(tok, planID, priceID, code)
		gw.mode.Store(gwHang)
		gw.queries.Store(0)
		start := time.Now()
		st, body := s.api(s.pub, tok, http.MethodPost, "/v1/orders/"+orderID.String()+"/cancel", "")
		took := time.Since(start)
		if st != http.StatusOK {
			t.Fatalf("渠道卡住时应照常取消，得到 %d %s", st, body)
		}
		if took < 5500*time.Millisecond || took > 9*time.Second {
			t.Fatalf("应在约 6 秒放弃查询，实际 %s", took)
		}
		if got := statusOf(orderID.String()); got != "cancelled" {
			t.Fatalf("订单应已取消，得到 %s", got)
		}
		if gw.queries.Load() != 1 {
			t.Fatalf("应查一次单，查了 %d 次", gw.queries.Load())
		}
		t.Logf("卡住的渠道：取消耗时 %s", took.Round(10*time.Millisecond))
	}

	// —— 没发起支付不查 ——
	{
		gw.queries.Store(0)
		st, body := s.api(s.pub, tok, http.MethodPost, "/v1/orders",
			`{"plan_id":"`+planID.String()+`","price_id":"`+priceID.String()+`","new_copy":true,"label":"测试-`+randHex(6)+`"}`)
		if st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("下单 %d %s", st, body)
		}
		id := decode[struct {
			OrderID string `json:"order_id"`
		}](t, body).OrderID
		if st, body := s.api(s.pub, tok, http.MethodPost, "/v1/orders/"+id+"/cancel", ""); st != http.StatusOK {
			t.Fatalf("取消 %d %s", st, body)
		}
		if gw.queries.Load() != 0 {
			t.Fatalf("没发起过支付不应查渠道，查了 %d 次", gw.queries.Load())
		}
		if got := statusOf(id); got != "cancelled" {
			t.Fatalf("订单应已取消，得到 %s", got)
		}
	}
}
