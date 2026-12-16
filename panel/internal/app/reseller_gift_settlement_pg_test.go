package app

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	resellersvc "github.com/aegispanel/aegis/internal/module/reseller/service"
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

func shopGiftSetup(t *testing.T) *giftEnv {
	e := giftSetup(t)
	e.setGiftSwitch("release.reseller.shop_managed", true)
	t.Cleanup(func() { e.setGiftSwitch("release.reseller.shop_managed", false) })
	return e
}

func TestResellerGiftSettlement(t *testing.T) {
	e := shopGiftSetup(t)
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
	if st, _ := e.shopRedeem(codes[b], randHex(64)); st != http.StatusConflict {
		t.Fatalf("已作废卡兑换 %d", st)
	}
	if st, _ := e.shopRedeem(codes[a], randHex(64)); st != http.StatusOK || e.balance(e.resUID) != before-1200 {
		t.Fatalf("改价后兑换 %d，应扣 1600 × 75%%，余额 %d → %d", st, before, e.balance(e.resUID))
	}
	e.checkCard(e.resTok, a, "redeemed", true, 1200)
	if st, _ := e.refund(e.resTok, a); st != http.StatusConflict || e.balance(e.resUID) != before-1200 {
		t.Fatalf("已兑卡退款 %d，余额 %d", st, e.balance(e.resUID))
	}
	s.assertLedgerBalanced()
}

func TestResellerGiftBalanceRetryAndIsolation(t *testing.T) {
	e := shopGiftSetup(t)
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
	token := randHex(64)
	if st, _ := e.shopRedeem(codes[id], token); st != http.StatusConflict || e.balance(owner) != 799 || e.balance(e.resUID) != 20000 || s.count(`SELECT count(*) FROM subscriptions WHERE user_id=?`, owner) != 0 {
		t.Fatalf("差一分时兑换 %d，两商户余额 %d、%d", st, e.balance(owner), e.balance(e.resUID))
	}
	e.checkCard(tok, id, "revealed", true, 0)
	if st, b := s.api(s.adm, e.admTok, http.MethodPost, "/v1/users/"+owner.String()+"/balance", `{"amount":1,"reason":"补足礼品卡差额"}`); st != http.StatusOK && st != http.StatusCreated {
		t.Fatalf("补余额 %d %s", st, b)
	}
	if st, _ := e.shopRedeem(codes[id], token); st != http.StatusOK || e.balance(owner) != 0 || e.balance(e.resUID) != 20000 {
		t.Fatalf("充值重试 %d，两商户余额 %d、%d", st, e.balance(owner), e.balance(e.resUID))
	}
	e.checkCard(tok, id, "redeemed", true, 800)
	s.assertLedgerBalanced()
}

func TestResellerGiftConcurrentCharge(t *testing.T) {
	e := shopGiftSetup(t)
	before := e.balance(e.resUID)
	ids, _ := e.open(e.resTok, 1)
	st, codes := e.reveal(e.resTok, ids[0])
	code := codes[ids[0]]
	if st != http.StatusOK || code == "" {
		t.Fatalf("取卡失败 %d", st)
	}
	token := randHex(64)
	var results [4]struct {
		status int
		body   string
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-start
			results[i].status, results[i].body = e.shopRedeem(code, token)
		})
	}
	close(start)
	wg.Wait()
	var first holding
	for _, r := range results {
		h := decode[holding](t, r.body)
		if r.status != http.StatusOK || !strings.HasPrefix(h.Link, "https://rsub.example.test/") || strings.Contains(r.body, `"holder_id"`) || (first.Link != "" && h != first) {
			t.Fatalf("并发兑换未返回同一份订阅：%d", r.status)
		}
		first = h
	}
	if st, b := e.shopRedeem(code, token); first.Link == "" || st != http.StatusOK || decode[holding](t, b) != first {
		t.Fatalf("并发兑换后重试未拿回原订阅：%d", st)
	}
	if got := e.balance(e.resUID); got != before-800 || e.s.count(`SELECT count(*) FROM subscriptions WHERE user_id=? AND reseller AND NOT gift_card AND activation_pending`, e.resUID) != 1 {
		t.Fatalf("并发兑换应只开一份、扣一次：余额 %d → %d", before, got)
	}
	e.checkCard(e.resTok, ids[0], "redeemed", true, 800)
	if st, _ := e.s.do(e.s.pub, "GET", linkPath(t, first.Link), "", map[string]string{"Host": "rsub.example.test", "User-Agent": "clash-verge/v2.0.0"}); st != 200 || e.s.count(`SELECT count(*) FROM subscriptions WHERE user_id=? AND reseller AND NOT activation_pending`, e.resUID) != 1 {
		t.Fatalf("首次拉取未激活 %d", st)
	}
	e.s.exec(`UPDATE reseller_gift_cards SET redeemed_at=redeemed_at-interval '6 minutes' WHERE id=?`, ids[0])
	if st, _ := e.shopRedeem(code, token); st != 409 {
		t.Fatalf("超时重试 %d", st)
	}
	e.s.assertLedgerBalanced()
}

func (e *giftEnv) shopRedeem(code, token string) (int, string) {
	return e.public("/v1/redeem", fmt.Sprintf(`{"code":%q,"retry_token":%q}`, code, token))
}

func (e *giftEnv) bindShop(host string) resellersvc.ShopBinding {
	t := e.s.t
	t.Helper()
	if err := e.s.db.Conn(t.Context()).Exec(`INSERT INTO reseller_shop_domains(owner,host,status,valid_until) VALUES (?,?,'active',now()+interval '1 hour')`, e.resUID, host).Error; err != nil {
		t.Fatal(err)
	}
	b, err := e.s.svc.reseller.ShopHost(t.Context(), host)
	if err != nil || b.Owner != e.resUID {
		t.Fatalf("绑定失败: %v", err)
	}
	return b
}

func TestShopUnboundDuringRedeem(t *testing.T) {
	e := shopGiftSetup(t)
	ids, _ := e.open(e.resTok, 1)
	_, codes := e.reveal(e.resTok, ids[0])
	before := e.balance(e.resUID)
	host := randHex(12) + ".example.test"
	unbindings := func() {
		if err := e.s.db.Conn(t.Context()).Exec(`DELETE FROM reseller_shop_domains WHERE owner=?`, e.resUID).Error; err != nil {
			t.Fatal(err)
		}
	}
	stale := resellersvc.WithShopOwner(t.Context(), e.bindShop(host))
	unbindings()
	fresh := resellersvc.WithShopOwner(t.Context(), e.bindShop(host))
	code, token := codes[ids[0]], randHex(64)
	redeem := e.s.svc.reseller.RedeemGiftCard
	if _, err := redeem(stale, code, "", token); !errors.Is(err, resellersvc.ErrGiftCodeUnusable) || e.balance(e.resUID) != before {
		t.Fatalf("解绑后仍允许兑换: %v", err)
	}
	if _, err := redeem(fresh, code, "", token); err != nil {
		t.Fatal(err)
	}
	unbindings()
	if _, err := redeem(fresh, code, "", token); !errors.Is(err, resellersvc.ErrGiftCodeUnusable) {
		t.Fatalf("解绑后仍允许重试: %v", err)
	}
}

func TestResellerGiftShopManagement(t *testing.T) {
	e := shopGiftSetup(t)
	s := e.s
	otherID, other := e.reseller(1)
	ids, _ := e.open(e.resTok, 1)
	// 关回去不能改变已发卡；后续批次重新走持有人规则。
	e.setGiftSwitch("release.reseller.shop_managed", false)
	next, _ := e.open(e.resTok, 1)
	if s.count(`SELECT count(*) FROM reseller_gift_cards WHERE id=? AND NOT shop_managed AND pay_on_redeem`, next[0]) != 1 {
		t.Fatal("关闭后仍发行店铺管理卡")
	}
	_, codes := e.reveal(e.resTok, ids[0])
	code, token := codes[ids[0]], randHex(64)
	foreign := resellersvc.WithShopOwner(t.Context(), resellersvc.ShopBinding{Owner: otherID})
	if _, err := s.svc.reseller.PreviewGiftCard(foreign, code); !errors.Is(err, resellersvc.ErrGiftCodeUnusable) {
		t.Fatalf("跨店预览: %v", err)
	}
	if _, err := s.svc.reseller.RedeemGiftCard(foreign, code, "", token); !errors.Is(err, resellersvc.ErrGiftCodeUnusable) {
		t.Fatalf("跨店兑换: %v", err)
	}
	body := fmt.Sprintf(`{"code":%q}`, code)
	const cards = "/v1/me/reseller/gift-cards"
	if st, b := e.public("/v1/redeem/preview", body); st != 200 || !strings.Contains(b, `"shop_managed":true`) {
		t.Fatalf("预览 %d", st)
	}
	if st, _ := s.api(s.pub, e.resTok, "POST", cards+"/lookup", body); st != 404 {
		t.Fatalf("未兑查单 %d", st)
	}
	for _, bad := range []string{"", token[:63], strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		if st, _ := e.shopRedeem(code, bad); st != 422 {
			t.Fatalf("无效重试令牌 %d", st)
		}
	}
	before := e.balance(e.resUID)
	st, b := e.shopRedeem(code, token)
	if st != 200 {
		t.Fatalf("兑换 %d", st)
	}
	link := decode[holding](t, b).Link
	own := resellersvc.WithShopOwner(t.Context(), e.bindShop(randHex(12)+".example.test"))
	if retry, err := s.svc.reseller.RedeemGiftCard(own, code, "", token); err != nil || retry.View.Link != link {
		t.Fatalf("本店重试: %v", err)
	}
	if _, err := s.svc.reseller.RedeemGiftCard(foreign, code, "", token); !errors.Is(err, resellersvc.ErrGiftCodeUnusable) {
		t.Fatalf("跨店重试: %v", err)
	}
	if st, _ := e.shopRedeem(code, randHex(64)); st != 409 {
		t.Fatalf("异令牌重试 %d", st)
	}
	if st, _ := s.api(s.pub, other, "POST", cards+"/lookup", body); st != 404 {
		t.Fatalf("跨店查单 %d", st)
	}
	st, b = s.api(s.pub, e.resTok, "POST", cards+"/lookup", body)
	id := decode[map[string]string](t, b)["subscription_id"]
	if st != 200 || id == "" {
		t.Fatalf("本店查单 %d", st)
	}
	if st, b := s.api(s.pub, e.resTok, "GET", cards, ""); st != 200 || !strings.Contains(b, `"subscription_id":"`+id+`"`) || !strings.Contains(b, `"shop_managed":true`) {
		t.Fatalf("列表缺订阅 %d", st)
	}
	root := "/v1/me/reseller/subscriptions/" + id
	if st, _ := s.api(s.pub, e.resTok, "POST", root+"/rotate", `{}`); st != 200 {
		t.Fatalf("店铺重置 %d", st)
	}
	if st, b := e.shopRedeem(code, token); st != 409 || strings.Contains(b, "rsub.example.test") {
		t.Fatalf("重置后重试 %d", st)
	}
	if st, _ := s.do(s.pub, "GET", linkPath(t, link), "", map[string]string{"Host": "rsub.example.test", "User-Agent": "clash-verge/v2.0.0"}); st == 200 {
		t.Fatal("重置后旧链接仍可用")
	}
	if st, _ := s.api(s.pub, e.resTok, "POST", root+"/destroy", `{}`); st != 200 || e.balance(e.resUID) != before {
		t.Fatalf("店铺销毁 %d 余额 %d → %d", st, before, e.balance(e.resUID))
	}
	old, _ := e.prepaid(1)
	_, legacy := e.reveal(e.resTok, old[0])
	if _, err := s.svc.reseller.PreviewGiftCard(own, legacy[old[0]]); !errors.Is(err, resellersvc.ErrGiftCodeUnusable) {
		t.Fatalf("本店旧卡预览: %v", err)
	}
	if _, err := s.svc.reseller.RedeemGiftCard(own, legacy[old[0]], "redeem-pass-1", token); !errors.Is(err, resellersvc.ErrGiftCodeUnusable) {
		t.Fatalf("本店旧卡兑换: %v", err)
	}
	s.assertLedgerBalanced()
}
