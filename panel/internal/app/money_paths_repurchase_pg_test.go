package app

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// withCommission 给 referee 绑上邀请人、把全局佣金比例设成 10%（用例结束改回 0，设置表不随用例清空）；回邀请人 id。
func (e *lateEnv) withCommission(referees ...uuid.UUID) uuid.UUID {
	e.t.Helper()
	referrer, _ := e.user()
	for _, id := range referees {
		e.exec(`INSERT INTO referrals (referee_user_id, referrer_user_id) VALUES (?, ?)`, id, referrer)
	}
	setRate := func(p int) {
		if err := e.svc.settings.SetCommission(asAdmin(e.adminID), settingssvc.CommissionUpdate{RatePercent: &p}); err != nil {
			e.t.Fatal(err)
		}
	}
	setRate(10)
	e.t.Cleanup(func() { setRate(0) })
	return referrer
}

// 关单 1 分钟内到的迟到款自动按原单重买（真实路径，迁移 00134）：用户端真接口下单、发起易支付、取消，
// 渠道的成功回调随即经真路由推进来 → 钱进挂账转入余额，同一事务里系统按原单新开一张、余额全额付清并开通。
// 余额净额回到付款前；用户只收到开通通知，没有「已转入余额」；案上记了新单；余额付款不计佣
// （对照：同一邀请人名下另一人用渠道付款的单照常计佣，证明佣金这条线是接通的）。
// 跑法：PANDORA_TEST_DATABASE_URL=… go test ./internal/app -run TestLateRepurchaseRealPath
func TestLateRepurchaseRealPath(t *testing.T) {
	e := newLateEnv(t)
	userID, tok := e.user()
	otherID, otherTok := e.user()
	e.withCommission(userID, otherID)

	// 对照：另一人正常付款，计佣一条
	otherOrder, otherOTN := e.buyAndPay(otherTok, e.planID, e.priceID, e.code)
	if st, body := e.epayCallback(e.code, "EP-OTHER-1", otherOTN, 1000); st != http.StatusOK || body != "success" {
		t.Fatalf("对照回调 %d %s", st, body)
	}
	if n := e.count(`SELECT count(*) FROM commission_entries WHERE order_id = ?`, otherOrder); n != 1 {
		t.Fatalf("对照：渠道付款的单应计佣 1 条，得到 %d", n)
	}

	before := e.balance(tok)
	orderID, outTradeNo := e.buyThenCancel(tok)
	if st, body := e.epayCallback(e.code, "EP-LATE-2", outTradeNo, 1000); st != http.StatusOK || body != "success" {
		t.Fatalf("迟到回调 %d %s", st, body)
	}

	caseID, rebuy := e.lateCase(orderID)
	if rebuy == nil {
		t.Fatal("关单 1 分钟内到账应已自动重买，案上没有新单")
	}
	newID := *rebuy
	var status, kind string
	var orderNo, fromNo string
	e.scan(`SELECT status, kind, order_no FROM orders WHERE id = ?`, []any{newID}, &status, &kind, &orderNo)
	e.scan(`SELECT order_no FROM orders WHERE id = ?`, []any{orderID}, &fromNo)
	if status != "fulfilled" || kind != "new" || orderNo == fromNo {
		t.Fatalf("新单 %s / %s / %s（原单 %s）", status, kind, orderNo, fromNo)
	}
	var origStatus string
	e.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &origStatus)
	if origStatus != "cancelled" {
		t.Fatalf("原单仍应是已取消，得到 %s", origStatus)
	}
	if n := e.count(`SELECT count(*) FROM subscriptions WHERE user_id = ? AND source_order_id = ? AND plan_id = ?`, userID, newID, e.planID); n != 1 {
		t.Fatalf("新单应开出 1 份，得到 %d", n)
	}
	if n := e.count(`SELECT count(*) FROM subscriptions WHERE user_id = ?`, userID); n != 1 {
		t.Fatalf("用户名下应只有 1 份，得到 %d", n)
	}
	// 付款 10 元进余额，再用余额付掉新单：净额回到付款前
	if b := e.balance(tok); b != before {
		t.Fatalf("余额应回到付款前的 %d 分，得到 %d", before, b)
	}
	if n := e.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'late_payment_applied'`); n != 1 {
		t.Fatalf("late_payment_applied %d 笔", n)
	}
	e.assertLedgerBalanced()
	if n := e.count(`SELECT count(*) FROM audit_events WHERE action = 'order.late_repurchased' AND resource_id = ? AND data->>'from_order_no' = ?`, newID, fromNo); n != 1 {
		t.Fatalf("重买审计 %d 条", n)
	}
	if n := e.count(`SELECT count(*) FROM commission_entries WHERE order_id IN (?, ?)`, newID, orderID); n != 0 {
		t.Fatalf("余额付清的重买单不计佣，得到 %d 条", n)
	}

	e.scanNotify()
	if n := e.count(`SELECT count(*) FROM notification_events WHERE dedupe_key = ?`, "order-paid:"+newID.String()); n != 1 {
		t.Fatalf("新单开通通知应有 1 条，得到 %d", n)
	}
	if n := e.count(`SELECT count(*) FROM notification_inbox WHERE template_code = 'order.paid' AND user_id = ?`, userID); n != 1 {
		t.Fatalf("用户应有一条开通站内信，得到 %d", n)
	}
	for _, key := range []string{"late-applied:" + caseID.String(), "admin-late-applied:" + caseID.String()} {
		if n := e.count(`SELECT count(*) FROM notification_events WHERE dedupe_key = ?`, key); n != 0 {
			t.Fatalf("重买了就不该发 %s，得到 %d", key, n)
		}
	}
	if n := e.count(`SELECT count(*) FROM notification_inbox WHERE template_code = 'order.late_applied' AND user_id = ?`, userID); n != 0 {
		t.Fatalf("重买了就不该有「已转入余额」站内信，得到 %d", n)
	}

	// 渠道重推同一笔：不再开案、不再买第二张
	if st, body := e.epayCallback(e.code, "EP-LATE-2", outTradeNo, 1000); st != http.StatusOK || body != "success" {
		t.Fatalf("重推 %d %s", st, body)
	}
	if n := e.count(`SELECT count(*) FROM orders WHERE user_id = ?`, userID); n != 2 {
		t.Fatalf("重推后订单应仍是 2 张，得到 %d", n)
	}
	if b := e.balance(tok); b != before {
		t.Fatalf("重推后余额应仍是 %d 分，得到 %d", before, b)
	}
	e.assertLedgerBalanced()
}

// 关单 1 分钟内到账，但取消之后管理员经后台真接口把套餐停售或改了价：不重买，钱留在余额，「已转入余额」通知照发。
// 跑法：PANDORA_TEST_DATABASE_URL=… go test ./internal/app -run TestLateNoRepurchaseRealPath
func TestLateNoRepurchaseRealPath(t *testing.T) {
	e := newLateEnv(t)
	rowVersion := func() string {
		var v int64
		e.scan(`SELECT row_version FROM plans WHERE id = ?`, []any{e.planID}, &v)
		return strconv.FormatInt(v, 10)
	}
	for _, tc := range []struct {
		name, path string
		body       func() string
	}{
		{name: "改价", path: "", body: func() string {
			// 整张表单保存，只改月付价；其余照套餐现值（e.plan 建的：100 GiB、3 台设备、public、新购续费变更都开）
			var name string
			e.scan(`SELECT name FROM plans WHERE id = ?`, []any{e.planID}, &name)
			return `{"expected_row_version":` + rowVersion() + `,"name":"` + name + `","visibility":"public","visible_group_ids":[],` +
				`"allow_new_purchase":true,"allow_renewal":true,"allow_upgrade":true,"recommended":false,` +
				`"traffic_bytes":107374182400,"max_devices":3,"pool_ids":[],"boosts":[],` +
				`"prices":[{"billing_interval":"month","interval_count":1,"unit_amount":1200}]}`
		}},
		{name: "停售", path: "/sales", body: func() string {
			return `{"expected_row_version":` + rowVersion() + `,"visibility":"public","visible_group_ids":[],` +
				`"allow_new_purchase":false,"allow_renewal":true,"allow_upgrade":true,"recommended":false}`
		}},
	} {
		userID, tok := e.user()
		// 每轮一个新的 10 元套餐，互不影响
		e.planID, e.priceID = e.plan(1000)
		orderID, outTradeNo := e.buyThenCancel(tok)
		if st, body := e.api(e.adm, e.adminTok, http.MethodPut, "/v1/plans/"+e.planID.String()+tc.path, tc.body()); st != http.StatusOK {
			t.Fatalf("%s：后台 %d %s", tc.name, st, body)
		}
		if st, body := e.epayCallback(e.code, "EP-NR-"+randHex(6), outTradeNo, 1000); st != http.StatusOK || body != "success" {
			t.Fatalf("%s：迟到回调 %d %s", tc.name, st, body)
		}
		e.assertLateApplied(userID, orderID, tok, 1000)
		if n := e.count(`SELECT count(*) FROM audit_events WHERE action = 'order.late_repurchased' AND data->>'from_order_id' = ?`, orderID.String()); n != 0 {
			t.Fatalf("%s：不该写重买审计，得到 %d", tc.name, n)
		}
	}
}
