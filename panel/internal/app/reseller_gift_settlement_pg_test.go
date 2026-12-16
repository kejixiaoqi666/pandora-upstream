package app

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
)

// 用指针区分接口确实返回了 false、0 和漏了字段。
func (e *giftEnv) checkCard(tok, id, status string, deferred bool, cents int64) {
	t := e.s.t
	t.Helper()
	st, b := e.s.api(e.s.pub, tok, http.MethodGet, "/v1/me/reseller/gift-cards", "")
	page := decode[struct {
		Items []struct {
			ID, Status  string
			PayOnRedeem *bool  `json:"pay_on_redeem"`
			UnitPrice   *int64 `json:"unit_price"`
		}
	}](t, b)
	for _, c := range page.Items {
		if st == http.StatusOK && c.ID == id && c.Status == status && c.PayOnRedeem != nil && *c.PayOnRedeem == deferred && c.UnitPrice != nil && *c.UnitPrice == cents {
			return
		}
	}
	t.Fatalf("卡 %s 应为 %s，兑换扣款=%t，实付 %d 分；列表 %d %s", id, status, deferred, cents, st, b)
}

func TestResellerGiftSettlement(t *testing.T) {
	e := giftSetup(t)
	s := e.s
	for _, extra := range []string{"", `,"pay_on_redeem":false`} {
		body := fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","count":1%s}`, e.planID, e.priceID, extra)
		if st, b := s.api(s.pub, e.resTok, http.MethodPost, "/v1/me/reseller/gift-cards/open", body); st != http.StatusConflict {
			t.Fatalf("没确认兑换时扣款：%d %s", st, b)
		}
	}
	old, _ := e.prepaid(1)
	e.checkCard(e.resTok, old[0], "stock", false, 800)
	before := e.balance(e.resUID)
	ids, quote := e.open(e.resTok, 2)
	if quote != 800 || e.balance(e.resUID) != before || s.count(`SELECT count(*) FROM subscriptions WHERE user_id=?`, e.resUID) != 1 {
		t.Fatalf("开卡参考价 %d，余额 %d → %d，应只存在旧卡订阅", quote, before, e.balance(e.resUID))
	}
	a, b := ids[0], ids[1]
	e.checkCard(e.resTok, a, "stock", true, 0)
	st, codes := e.reveal(e.resTok, ids...)
	if st != http.StatusOK || codes[a] == "" || codes[b] == "" {
		t.Fatalf("取卡失败 %d", st)
	}
	e.checkCard(e.resTok, a, "revealed", true, 0)

	// 走后台整表单保存，旧月价归档，另设季价，不能按原 price_id 或随便取一档。
	var version int64
	var pool, name string
	s.scan(`SELECT p.row_version,p.name,n.pool_id::text FROM plans p JOIN plan_node_pools n ON n.plan_id=p.id WHERE p.id=?`, []any{e.planID}, &version, &name, &pool)
	body := fmt.Sprintf(`{"expected_row_version":%d,"name":%q,"visibility":"public","allow_new_purchase":true,"allow_renewal":true,
		"allow_upgrade":true,"traffic_bytes":107374182400,"max_devices":3,"pool_ids":[%q],"boosts":[],
		"prices":[{"billing_interval":"month","interval_count":3,"unit_amount":4200},{"billing_interval":"month","interval_count":1,"unit_amount":1600}]}`, version, name, pool)
	if st, r := s.api(s.adm, e.admTok, http.MethodPut, "/v1/plans/"+e.planID.String(), body); st != http.StatusOK || s.count(`SELECT count(*) FROM prices WHERE id=? AND status='archived'`, e.priceID) != 1 {
		t.Fatalf("后台改价 %d %s", st, r)
	}
	if st, r := s.api(s.adm, e.admTok, http.MethodPatch, "/v1/resellers/"+e.resUID.String(), `{"discount_bp":2500,"confirm_above_unified":true}`); st != http.StatusOK && st != http.StatusNoContent {
		t.Fatalf("改分销折扣 %d %s", st, r)
	}
	st, r := e.refund(e.resTok, b)
	refund := decode[struct{ Total *int64 }](t, r)
	if st != http.StatusOK || refund.Total == nil || *refund.Total != 0 || e.balance(e.resUID) != before {
		t.Fatalf("已取未兑作废应退 0：%d %s，余额 %d", st, r, e.balance(e.resUID))
	}
	e.checkCard(e.resTok, b, "voided", true, 0)
	if st, _ := e.redeem(codes[b], "redeem-pass-1"); st != http.StatusConflict {
		t.Fatalf("已作废卡兑换 %d", st)
	}
	if st, _ := e.redeem(codes[a], "redeem-pass-1"); st != http.StatusOK || e.balance(e.resUID) != before-1200 {
		t.Fatalf("改价后兑换 %d，应扣 1600 × 75%%，余额 %d → %d", st, before, e.balance(e.resUID))
	}
	e.checkCard(e.resTok, a, "redeemed", true, 1200)
	if st, _ := e.refund(e.resTok, a); st != http.StatusConflict || e.balance(e.resUID) != before-1200 {
		t.Fatalf("已兑卡退款 %d，余额 %d", st, e.balance(e.resUID))
	}
	s.assertLedgerBalanced()
}

func TestResellerGiftBalanceRetryAndIsolation(t *testing.T) {
	e := giftSetup(t)
	s := e.s
	owner, tok := e.reseller(799)
	ids, _ := e.open(tok, 1)
	id := ids[0]
	other, _ := e.open(e.resTok, 1)
	if st, body := s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller/gift-cards", ""); st != http.StatusOK || decode[struct{ Total int }](t, body).Total != 1 {
		t.Fatalf("跨商户列表 %d %s", st, body)
	}
	if st, _ := e.reveal(e.resTok, other[0], id); st != http.StatusNotFound {
		t.Fatalf("混入别人的卡取卡密 %d", st)
	}
	st, codes := e.reveal(tok, id)
	if st != http.StatusOK || codes[id] == "" {
		t.Fatalf("余额不足仍应能取卡：%d", st)
	}
	if st, _ := e.refund(e.resTok, other[0], id); st != http.StatusNotFound {
		t.Fatalf("混入别人的卡作废 %d", st)
	}
	e.checkCard(e.resTok, other[0], "stock", true, 0)
	if st, _ := e.redeem(codes[id], "redeem-pass-1"); st != http.StatusConflict || e.balance(owner) != 799 || e.balance(e.resUID) != 20000 || s.count(`SELECT count(*) FROM subscriptions WHERE user_id=?`, owner) != 0 {
		t.Fatalf("差一分时兑换 %d，两商户余额 %d、%d", st, e.balance(owner), e.balance(e.resUID))
	}
	e.checkCard(tok, id, "revealed", true, 0)
	if st, b := s.api(s.adm, e.admTok, http.MethodPost, "/v1/users/"+owner.String()+"/balance", `{"amount":1,"reason":"补足礼品卡差额"}`); st != http.StatusOK && st != http.StatusCreated {
		t.Fatalf("补余额 %d %s", st, b)
	}
	if st, _ := e.redeem(codes[id], "redeem-pass-1"); st != http.StatusOK || e.balance(owner) != 0 || e.balance(e.resUID) != 20000 {
		t.Fatalf("充值重试 %d，两商户余额 %d、%d", st, e.balance(owner), e.balance(e.resUID))
	}
	e.checkCard(tok, id, "redeemed", true, 800)
	s.assertLedgerBalanced()
}

func TestResellerGiftConcurrentCharge(t *testing.T) {
	e := giftSetup(t)
	before := e.balance(e.resUID)
	ids, _ := e.open(e.resTok, 1)
	st, codes := e.reveal(e.resTok, ids[0])
	code := codes[ids[0]]
	if st != http.StatusOK || code == "" {
		t.Fatalf("取卡失败 %d", st)
	}
	const pwd = "redeem-pass-1"
	var results [4]struct {
		status int
		body   string
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-start
			results[i].status, results[i].body = e.redeem(code, pwd)
		})
	}
	close(start)
	wg.Wait()
	var first holding
	for _, r := range results {
		if r.status == http.StatusConflict {
			continue // 同时到的请求可能在锁内发现卡已兑换。
		}
		h := decode[holding](t, r.body)
		if r.status != http.StatusOK || h.Link == "" || h.HolderID == "" || (first.Link != "" && h != first) {
			t.Fatalf("并发兑换未返回同一份订阅：%d", r.status)
		}
		first = h
	}
	if st, b := e.redeem(code, pwd); first.Link == "" || st != http.StatusOK || decode[holding](t, b) != first {
		t.Fatalf("并发兑换后重试未拿回原订阅：%d", st)
	}
	if got := e.balance(e.resUID); got != before-800 || e.s.count(`SELECT count(*) FROM subscriptions WHERE user_id=? AND reseller AND gift_card`, e.resUID) != 1 {
		t.Fatalf("并发兑换应只开一份、扣一次：余额 %d → %d", before, got)
	}
	e.checkCard(e.resTok, ids[0], "redeemed", true, 800)
	e.s.assertLedgerBalanced()
}
