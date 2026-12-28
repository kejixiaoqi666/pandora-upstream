package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// 分销商分站的真实路径：开关、定价、客户免登录下单、渠道付款、自动开通、利润记成分站收益、在分站续费、销毁按拿货价退。
// 数字故意不对称：零售价 ¥20、分销折扣 20%（拿货价 ¥16）、分站售价 ¥24，利润每单 ¥8。

type shopOrderReply struct {
	OrderID string `json:"order_id"`
	Token   string `json:"token"`
	Kind    string `json:"kind"`
	Amount  int64  `json:"amount"`
}

type shopStatusReply struct {
	Status       string `json:"status"`
	Kind         string `json:"kind"`
	Amount       int64  `json:"amount"`
	Subscription *struct {
		Link string `json:"link"`
	} `json:"subscription"`
}

func (e *giftEnv) shopGet(path string) (int, string) {
	return e.s.do(e.s.pub, http.MethodGet, path, "", map[string]string{"Host": "rsub.example.test"})
}

// shopBuy 在分站下单、付款、推一笔渠道成功回调，回订单。
func (e *giftEnv) shopBuy(code, provider, body string, cents int64) shopOrderReply {
	s := e.s
	s.t.Helper()
	st, b := e.public("/v1/shop/orders", body)
	if st != http.StatusCreated {
		s.t.Fatalf("分站下单 %d %s", st, b)
	}
	o := decode[shopOrderReply](s.t, b)
	if o.Amount != cents || len(o.Token) != 64 {
		s.t.Fatalf("分站单应付 %d 分、带 64 位凭据：%s", cents, b)
	}
	st, b = e.public("/v1/shop/orders/"+o.OrderID+"/pay", fmt.Sprintf(`{"s":%q,"token":%q,"provider":%q}`, code, o.Token, provider))
	if st != http.StatusCreated || strings.Contains(b, o.Token) {
		s.t.Fatalf("分站付款 %d %s（回跳地址不能带凭据）", st, b)
	}
	var otn string
	s.scan(`SELECT out_trade_no FROM payment_intents WHERE order_id = ? ORDER BY created_at DESC LIMIT 1`, []any{o.OrderID}, &otn)
	if st, b := s.epayCallback(provider, "T-"+randHex(8), otn, cents); st != http.StatusOK {
		s.t.Fatalf("渠道回调 %d %s", st, b)
	}
	return o
}

func (e *giftEnv) shopStatus(code string, o shopOrderReply) shopStatusReply {
	e.s.t.Helper()
	st, b := e.public("/v1/shop/orders/"+o.OrderID, fmt.Sprintf(`{"s":%q,"token":%q}`, code, o.Token))
	if st != http.StatusOK {
		e.s.t.Fatalf("查单 %d %s", st, b)
	}
	return decode[shopStatusReply](e.s.t, b)
}

func TestResellerStorefrontPath(t *testing.T) {
	e := giftSetup(t)
	s := e.s
	_, priceID := s.planWithServingNode(2000)
	gw := newFakeGateway(t)
	provider := s.epayProvider(gw.srv.URL)
	balance := e.balance(e.resUID)

	// 开关关着：分销中心不给开，总览说没放出来
	if st, _ := s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller/storefront", ""); st != http.StatusServiceUnavailable {
		t.Fatalf("开关关着读分站应 503：%d", st)
	}
	if _, b := s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller", ""); !strings.Contains(b, `"storefront_released":false`) {
		t.Fatalf("总览应说分站没放出来：%s", b)
	}
	s.enableSwitch(e.admTok, settingssvc.SwitchReleaseResellerStorefront)

	// 售价低于拿货价 ¥16 被拒，原话写在那一档上
	put := func(enabled bool, cents int64) (int, string) {
		return s.api(s.pub, e.resTok, http.MethodPut, "/v1/me/reseller/storefront",
			fmt.Sprintf(`{"enabled":%t,"title":"小蓝加速","prices":[{"price_id":"%s","amount":%d}]}`, enabled, priceID, cents))
	}
	if st, b := put(true, 1599); st != http.StatusUnprocessableEntity || !strings.Contains(b, "prices."+priceID.String()) || !strings.Contains(b, "16.00") {
		t.Fatalf("低于拿货价应 422：%d %s", st, b)
	}
	st, b := put(true, 2400)
	view := decode[struct {
		Code, URL string
		Items     []struct {
			PriceID string `json:"price_id"`
			Cost    int64  `json:"cost"`
			Amount  *int64 `json:"amount"`
		}
	}](t, b)
	if st != http.StatusOK || len(view.Code) != 8 || view.URL != "https://rsub.example.test/shop?s="+view.Code {
		t.Fatalf("保存分站 %d %s", st, b)
	}
	for _, it := range view.Items {
		if it.PriceID == priceID.String() && (it.Cost != 1600 || it.Amount == nil || *it.Amount != 2400) {
			t.Fatalf("价格表这一档应是拿货价 1600、售价 2400：%s", b)
		}
	}
	code := view.Code

	// 客户首页只看到标了价的这一档，金额是分站售价
	st, b = e.shopGet("/v1/shop?s=" + code)
	if st != http.StatusOK || !strings.Contains(b, `"title":"小蓝加速"`) || !strings.Contains(b, priceID.String()) ||
		!strings.Contains(b, `"amount":2400`) || strings.Contains(b, `"amount":2000`) {
		t.Fatalf("分站首页 %d %s", st, b)
	}
	if st, _ := e.shopGet("/v1/shop?s=zzzzzzzz"); st != http.StatusNotFound {
		t.Fatalf("没有的编号应 404：%d", st)
	}

	// 新买：凭据不对不能付、不能查
	o := e.shopBuy(code, provider, fmt.Sprintf(`{"s":%q,"price_id":"%s"}`, code, priceID), 2400)
	if st, _ := e.public("/v1/shop/orders/"+o.OrderID, fmt.Sprintf(`{"s":%q,"token":%q}`, code, randHex(64))); st != http.StatusNotFound {
		t.Fatalf("凭据不对查单应 404：%d", st)
	}
	got := e.shopStatus(code, o)
	if got.Status != "fulfilled" || got.Subscription == nil || got.Subscription.Link == "" || got.Kind != "new" {
		t.Fatalf("付款后应自动开通：%+v", got)
	}
	// 分销商余额不动；利润 ¥8 记成他本人的一条分站收益
	if e.balance(e.resUID) != balance {
		t.Fatalf("分站单不碰分销商余额：%d → %d", balance, e.balance(e.resUID))
	}
	if n := s.count(`SELECT count(*) FROM commission_entries WHERE order_id = ? AND source = 'shop' AND referrer_user_id = ?
		AND commission_amount = 8 AND status = 'pending'`, o.OrderID, e.resUID); n != 1 {
		t.Fatalf("应记一条 ¥8 的分站收益，实际 %d 条", n)
	}
	// 分销商自己的「我的订单」里没有分站单；分销中心的分站订单里有，利润 800 分
	if _, b := s.api(s.pub, e.resTok, http.MethodGet, "/v1/orders", ""); strings.Contains(b, o.OrderID) {
		t.Fatalf("我的订单不该列分站单：%s", b)
	}
	if _, b := s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller/storefront/orders", ""); !strings.Contains(b, `"profit":800`) || !strings.Contains(b, `"amount":2400`) {
		t.Fatalf("分站订单列表 %s", b)
	}
	if _, b := s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/commission", ""); !strings.Contains(b, `"source":"shop"`) || !strings.Contains(b, `"paid_invitees":0`) {
		t.Fatalf("邀请返利页应能看到分站收益，且不把自己算成付费邀请人：%s", b)
	}

	// 在分站续费：按订阅链接认出来，续同一档，再记 ¥8
	link := got.Subscription.Link
	st, b = e.public("/v1/shop/renew/lookup", fmt.Sprintf(`{"s":%q,"link":%q}`, code, link))
	if st != http.StatusOK || !strings.Contains(b, `"renewable":true`) || !strings.Contains(b, `"amount":2400`) {
		t.Fatalf("续费前查订阅 %d %s", st, b)
	}
	if st, _ := e.public("/v1/shop/renew/lookup", fmt.Sprintf(`{"s":%q,"link":%q}`, code, link+"x")); st != http.StatusNotFound {
		t.Fatalf("认不出的链接应 404：%d", st)
	}
	r := e.shopBuy(code, provider, fmt.Sprintf(`{"s":%q,"price_id":"%s","link":%q}`, code, priceID, link), 2400)
	// 续费单只回结果、不回链接：付款的人可能只是拿到了被分享的链接，分销商换链接后不能凭这张单拿到新链接
	if got := e.shopStatus(code, r); got.Status != "fulfilled" || got.Kind != "renewal" || got.Subscription == nil || got.Subscription.Link != "" {
		t.Fatalf("续费后应自动续上、且不回链接：%+v", got)
	}
	if n := s.count(`SELECT count(*) FROM commission_entries WHERE referrer_user_id = ? AND source = 'shop' AND commission_amount = 8`, e.resUID); n != 2 {
		t.Fatalf("两单应各记 ¥8，实际 %d 条", n)
	}
	if e.balance(e.resUID) != balance {
		t.Fatalf("续费也不碰余额：%d → %d", balance, e.balance(e.resUID))
	}

	// 全站「下单与支付」停机开关、分销总开关关着时，分站也不建单、不发起支付
	pending := func() (int, string) {
		return e.public("/v1/shop/orders", fmt.Sprintf(`{"s":%q,"price_id":"%s"}`, code, priceID))
	}
	st, b = pending()
	held := decode[shopOrderReply](t, b)
	if st != http.StatusCreated {
		t.Fatalf("先建一张待付单 %d %s", st, b)
	}
	if st, b := s.api(s.adm, e.admTok, http.MethodPost, "/v1/switches/billing.checkout", `{"enabled":false,"reason":"测试停机"}`); st != http.StatusOK {
		t.Fatalf("关停机开关 %d %s", st, b)
	}
	orders := s.count(`SELECT count(*) FROM orders WHERE channel = 'shop'`)
	if st, _ := pending(); st != http.StatusServiceUnavailable {
		t.Fatalf("停机时分站下单应 503：%d", st)
	}
	if st, _ := e.public("/v1/shop/orders/"+held.OrderID+"/pay", fmt.Sprintf(`{"s":%q,"token":%q,"provider":%q}`, code, held.Token, provider)); st != http.StatusServiceUnavailable {
		t.Fatalf("停机时分站付款应 503：%d", st)
	}
	if st, b := s.api(s.adm, e.admTok, http.MethodPost, "/v1/switches/billing.checkout", `{"enabled":true,"reason":""}`); st != http.StatusOK {
		t.Fatalf("开停机开关 %d %s", st, b)
	}
	if st, b := s.api(s.adm, e.admTok, http.MethodPost, "/v1/settings/reseller", `{"enabled":false,"discount_bp":2000,"daily_limit":200}`); st != http.StatusOK {
		t.Fatalf("关分销 %d %s", st, b)
	}
	if st, _ := pending(); st != http.StatusForbidden {
		t.Fatalf("分销关着时分站下单应 403：%d", st)
	}
	if st, b := s.api(s.adm, e.admTok, http.MethodPost, "/v1/settings/reseller", `{"enabled":true,"discount_bp":2000,"daily_limit":200}`); st != http.StatusOK {
		t.Fatalf("开分销 %d %s", st, b)
	}
	if n := s.count(`SELECT count(*) FROM orders WHERE channel = 'shop'`); n != orders {
		t.Fatalf("停机与关分销期间不该多出分站单：%d → %d", orders, n)
	}

	// 绑了自有域名：分站地址换成它，在那个域名上不带编号也能打开；别的分销商的编号在这个域名上打不开
	host := randHex(12) + ".example.test"
	e.bindShop(host)
	_, b = s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller/storefront", "")
	if !strings.Contains(b, `"url":"https://`+host+`/shop"`) {
		t.Fatalf("绑了域名后分站地址应是自有域名：%s", b)
	}
	onShop := func(path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "https://"+host+path, nil)
		req.Header.Set("X-Pandora-Shop", host)
		req.Header.Set("X-Real-IP", "198.51.100.8")
		w := httptest.NewRecorder()
		s.pub.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	if st, b := onShop("/v1/shop"); st != http.StatusOK || !strings.Contains(b, `"amount":2400`) {
		t.Fatalf("自有域名上的分站首页 %d %s", st, b)
	}
	if st, _ := onShop("/v1/shop?s=zzzzzzzz"); st != http.StatusNotFound {
		t.Fatalf("自有域名上用别的编号应 404：%d", st)
	}
	if st, _ := onShop("/v1/me/reseller/storefront"); st != http.StatusNotFound {
		t.Fatalf("自有域名上不能打开分销中心：%d", st)
	}

	// 分站关了：首页 404、不能再下单；已下的单照样能查
	if st, b := put(false, 2400); st != http.StatusOK {
		t.Fatalf("关分站 %d %s", st, b)
	}
	if st, _ := e.shopGet("/v1/shop?s=" + code); st != http.StatusNotFound {
		t.Fatalf("关了的分站应 404：%d", st)
	}
	if st, _ := e.public("/v1/shop/orders", fmt.Sprintf(`{"s":%q,"price_id":"%s"}`, code, priceID)); st != http.StatusNotFound {
		t.Fatalf("关了的分站不能下单：%d", st)
	}
	if got := e.shopStatus(code, o); got.Status != "fulfilled" {
		t.Fatalf("关了分站也要能查已付的单：%+v", got)
	}

	// 销毁按拿货价折算（两期 ¥32），不按售价（¥48）：利润已经记成收益，不能再退一遍；真销毁后余额恰好加上这笔，佣金不动
	var subID string
	s.scan(`SELECT subscription_id::text FROM orders WHERE id = ?`, []any{o.OrderID}, &subID)
	_, b = s.api(s.pub, e.resTok, http.MethodGet, "/v1/me/reseller/subscriptions/"+subID+"/destroy-preview", "")
	refund := decode[struct {
		Refund int64 `json:"refund"`
	}](t, b).Refund
	if refund > 3200 || refund < 3000 {
		t.Fatalf("销毁应按拿货价退约 3200 分，实际 %d：%s", refund, b)
	}
	if st, b := s.api(s.pub, e.resTok, http.MethodPost, "/v1/me/reseller/subscriptions/"+subID+"/destroy", ""); st != http.StatusOK {
		t.Fatalf("销毁 %d %s", st, b)
	}
	if got := e.balance(e.resUID); got != balance+refund {
		t.Fatalf("销毁后余额应为 %d + %d，实际 %d", balance, refund, got)
	}
	if n := s.count(`SELECT count(*) FROM commission_entries WHERE referrer_user_id = ? AND source = 'shop' AND status <> 'voided'`, e.resUID); n != 2 {
		t.Fatalf("销毁不动分站收益，应仍有 2 条，实际 %d", n)
	}
	s.assertLedgerBalanced()
}
