package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/payment/provider/epay"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

var deepHuntMoneyTables = append(append([]string(nil), moneyPathTables...),
	"coupons", "coupon_redemptions",
	"gift_card_redemptions", "gift_card_codes", "gift_card_batches", "gift_card_templates",
	"withdrawals", "commission_transfers", "commission_forfeitures", "idempotency_keys",
)

func (s *stack) sealAndInsertProvider(adapter, baseURL, merchantID, key, webhookSecret, notifyDomain string) string {
	s.t.Helper()
	code := adapter + "-" + randHex(8)
	id := uuid.Must(uuid.NewV7())
	plain, _ := json.Marshal(map[string]string{
		"merchant_id":    merchantID,
		"key":            key,
		"webhook_secret": webhookSecret,
	})
	sealed, err := s.svc.sealer.Seal(plain, []byte("payment_provider:"+id.String()))
	if err != nil {
		s.t.Fatal(err)
	}
	s.exec(`
INSERT INTO payment_providers (id, code, adapter, display_name, credentials_sealed, base_url, methods, default_method,
                               notify_domain, allow_private_host, min_amount, enabled, accepting_new)
VALUES (?, ?, ?, ?, ?, ?, '[]'::jsonb, '', ?, true, 0.01, true, true)`,
		id, code, adapter, adapter+"测试", sealed, baseURL, notifyDomain)
	return code
}

func hmacSHA256Hex(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func coinpaymentsSig(secret, method, fullURL, clientID, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("\ufeff"))
	mac.Write([]byte(strings.ToUpper(method)))
	mac.Write([]byte(fullURL))
	mac.Write([]byte(clientID))
	mac.Write([]byte(ts))
	mac.Write(body)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// TestMoneyDeepHuntFourProviders 验证四个渠道（epay / btcpay / coinbase / coinpayments）的：
// 1. 坏签名、金额不符、币种不符、部分付款均不得激活订单或入账；
// 2. 合法回调 8 并发重放 + 顺序重放只结算一次、账本借贷恒平；
// 3. 退单先行 + 滞后成功回调通过真 HTTP Webhook 入口被拦截且不激活订单。
func TestMoneyDeepHuntFourProviders(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntMoneyTables...)
	planID, priceID := s.plan(1000)

	t.Run("epay_bad_sig_amount_mismatch_refund_before_success_and_concurrent_dup", func(t *testing.T) {
		gw := newFakeGateway(t)
		code := s.epayProvider(gw.srv.URL)
		_, tok := s.user()

		// 订单 A：坏签名与低金额回调均不能付款
		orderA, otnA := s.buyAndPay(tok, planID, priceID, code)
		// 坏签名
		qBad := url.Values{}
		qBad.Set("pid", testEpayPID)
		qBad.Set("trade_no", "EP-BAD-1")
		qBad.Set("out_trade_no", otnA)
		qBad.Set("type", "alipay")
		qBad.Set("money", "10.00")
		qBad.Set("trade_status", "TRADE_SUCCESS")
		qBad.Set("sign", "00000000000000000000000000000000")
		qBad.Set("sign_type", "MD5")
		s.do(s.pub, http.MethodGet, "/v1/webhooks/payments/"+code+"?"+qBad.Encode(), "", nil)
		// 金额不符（只给 1.00 元，订单要 10.00 元）
		s.epayCallback(code, "EP-UNDER-1", otnA, 100)
		var stA string
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderA}, &stA)
		if stA == "paid" || stA == "fulfilled" {
			t.Fatalf("epay 坏签名/少付金额后订单不应付款，实际 status=%s", stA)
		}

		// 正常签名 8 并发重放：只入一笔账、只开通一张订阅
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.epayCallback(code, "EP-OK-1", otnA, 1000)
			}()
		}
		wg.Wait()
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderA}, &stA)
		if stA != "fulfilled" {
			t.Fatalf("epay 正常回调后应 fulfilled，实际 %s", stA)
		}
		if cnt := s.count(`SELECT count(*) FROM payments WHERE order_id = ?`, orderA); cnt != 1 {
			t.Fatalf("epay 8 并发重放后收款记录数应为 1，实际 %d", cnt)
		}

		// 订单 B：先来合法 TRADE_REFUND，再延迟到达 TRADE_SUCCESS（真实 HTTP 路径）
		orderB, otnB := s.buyAndPay(tok, planID, priceID, code)
		qRef := url.Values{}
		qRef.Set("pid", testEpayPID)
		qRef.Set("trade_no", "EP-REF-FIRST")
		qRef.Set("out_trade_no", otnB)
		qRef.Set("type", "alipay")
		qRef.Set("money", "10.00")
		qRef.Set("trade_status", "TRADE_REFUND")
		paramsRef := map[string]string{
			"pid": testEpayPID, "trade_no": "EP-REF-FIRST", "out_trade_no": otnB,
			"type": "alipay", "money": "10.00", "trade_status": "TRADE_REFUND",
		}
		qRef.Set("sign", epay.Sign(paramsRef, testEpayKey))
		qRef.Set("sign_type", "MD5")
		s.do(s.pub, http.MethodGet, "/v1/webhooks/payments/"+code+"?"+qRef.Encode(), "", nil)
		// 滞后的相同流水号 TRADE_SUCCESS
		s.epayCallback(code, "EP-REF-FIRST", otnB, 1000)
		var stB string
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderB}, &stB)
		if stB == "paid" || stB == "fulfilled" {
			t.Fatalf("退单先行后滞后成功回调不应激活订单 B，实际 %s", stB)
		}
		if cnt := s.count(`SELECT count(*) FROM payments WHERE order_id = ?`, orderB); cnt != 0 {
			t.Fatalf("订单 B 不应有入账流水，实际 %d", cnt)
		}
		s.assertLedgerBalanced()
	})

	t.Run("btcpay_currency_partial_mismatch_and_settled_dup", func(t *testing.T) {
		var mode atomic.Value
		mode.Store("normal")
		var invAmount atomic.Value
		invAmount.Store("10.00")
		var invCurrency atomic.Value
		invCurrency.Store("CNY")
		var addStatus atomic.Value
		addStatus.Store("None")
		var lastOTN atomic.Value
		lastOTN.Store("")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/stores/STORE1/invoices" {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				meta, _ := body["metadata"].(map[string]any)
				otn, _ := meta["orderId"].(string)
				lastOTN.Store(otn)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":           "BTCPAY-" + otn,
					"checkoutLink": "https://btcpay.example.test/i/" + otn,
					"amount":       "10.00",
					"currency":     "CNY",
					"status":       "New",
				})
				return
			}
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/stores/STORE1/invoices/") {
				invID := strings.TrimPrefix(r.URL.Path, "/api/v1/stores/STORE1/invoices/")
				otn, _ := lastOTN.Load().(string)
				st := "Settled"
				if mode.Load() == "processing" {
					st = "Processing"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":               invID,
					"storeId":          "STORE1",
					"amount":           invAmount.Load(),
					"currency":         invCurrency.Load(),
					"status":           st,
					"additionalStatus": addStatus.Load(),
					"metadata":         map[string]string{"orderId": otn},
				})
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		const btcSecret = "btc-wh-secret"
		code := s.sealAndInsertProvider("btcpay", srv.URL, "STORE1", "btc-api-key", btcSecret, "")
		_, tok := s.user()
		orderID, otn := s.buyAndPay(tok, planID, priceID, code)
		invID := "BTCPAY-" + otn
		whBody, _ := json.Marshal(map[string]any{
			"deliveryId": "d1", "webhookId": "w1", "type": "InvoiceSettled",
			"storeId": "STORE1", "invoiceId": invID,
		})

		// 1. 坏签名
		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{
			"BTCPay-Sig": "sha256=deadbeef",
		})
		// 2. 币种不符 USD
		invCurrency.Store("USD")
		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{
			"BTCPay-Sig": "sha256=" + hmacSHA256Hex(btcSecret, whBody),
		})
		invCurrency.Store("CNY")
		// 3. 部分付款 PaidPartial + Processing
		mode.Store("processing")
		addStatus.Store("PaidPartial")
		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{
			"BTCPay-Sig": "sha256=" + hmacSHA256Hex(btcSecret, whBody),
		})
		mode.Store("normal")
		addStatus.Store("None")
		// 4. 回查金额不符 9.00 != 10.00
		invAmount.Store("9.00")
		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{
			"BTCPay-Sig": "sha256=" + hmacSHA256Hex(btcSecret, whBody),
		})
		invAmount.Store("10.00")

		var ordSt string
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &ordSt)
		if ordSt == "paid" || ordSt == "fulfilled" {
			t.Fatalf("BTCPay 异常场景后订单不应已付，实际 %s", ordSt)
		}

		// 5. 合法回调并发 6 次
		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{
					"BTCPay-Sig": "sha256=" + hmacSHA256Hex(btcSecret, whBody),
				})
			}()
		}
		wg.Wait()
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &ordSt)
		if ordSt != "fulfilled" {
			t.Fatalf("BTCPay 合法回调应 fulfilled，实际 %s", ordSt)
		}
		if cnt := s.count(`SELECT count(*) FROM payments WHERE order_id = ?`, orderID); cnt != 1 {
			t.Fatalf("BTCPay 并发重放收款记录应为 1，实际 %d", cnt)
		}
		s.assertLedgerBalanced()
	})

	t.Run("coinbase_bad_sig_amount_currency_and_confirmed_dup", func(t *testing.T) {
		var chAmount, chCurrency atomic.Value
		chAmount.Store("10.00")
		chCurrency.Store("CNY")
		var lastOTN atomic.Value
		lastOTN.Store("")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost && r.URL.Path == "/charges" {
				var req map[string]any
				_ = json.NewDecoder(r.Body).Decode(&req)
				meta, _ := req["metadata"].(map[string]any)
				otn, _ := meta["outTradeNo"].(string)
				lastOTN.Store(otn)
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
					"id": "id-" + otn, "code": "CB-" + otn, "hosted_url": "https://commerce.example.test/charges/CB-" + otn,
					"pricing":  map[string]any{"local": map[string]string{"amount": "10.00", "currency": "CNY"}},
					"metadata": map[string]string{"outTradeNo": otn},
					"timeline": []map[string]string{{"status": "NEW"}},
				}})
				return
			}
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/charges/") {
				chargeCode := strings.TrimPrefix(r.URL.Path, "/charges/")
				otn, _ := lastOTN.Load().(string)
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
					"id": "id-" + chargeCode, "code": chargeCode, "hosted_url": "https://commerce.example.test/charges/" + chargeCode,
					"pricing":  map[string]any{"local": map[string]string{"amount": chAmount.Load().(string), "currency": chCurrency.Load().(string)}},
					"metadata": map[string]string{"outTradeNo": otn},
					"timeline": []map[string]string{{"status": "NEW"}, {"status": "COMPLETED"}},
				}})
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		const cbSecret = "cb-wh-secret"
		code := s.sealAndInsertProvider("coinbase", srv.URL, "", "cb-api-key", cbSecret, "")
		_, tok := s.user()
		orderID, otn := s.buyAndPay(tok, planID, priceID, code)
		chargeCode := "CB-" + otn
		whBody, _ := json.Marshal(map[string]any{
			"event": map[string]any{"id": "evt-1", "type": "charge:confirmed", "data": map[string]string{"code": chargeCode}},
		})

		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{"X-CC-Webhook-Signature": "bad"})
		chCurrency.Store("USD")
		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{"X-CC-Webhook-Signature": hmacSHA256Hex(cbSecret, whBody)})
		chCurrency.Store("CNY")
		chAmount.Store("5.00")
		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{"X-CC-Webhook-Signature": hmacSHA256Hex(cbSecret, whBody)})
		chAmount.Store("10.00")

		var ordSt string
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &ordSt)
		if ordSt == "paid" || ordSt == "fulfilled" {
			t.Fatalf("Coinbase 异常场景后不应已付，实际 %s", ordSt)
		}

		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{"X-CC-Webhook-Signature": hmacSHA256Hex(cbSecret, whBody)})
			}()
		}
		wg.Wait()
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &ordSt)
		if ordSt != "fulfilled" {
			t.Fatalf("Coinbase 合法回调后应 fulfilled，实际 %s", ordSt)
		}
		if cnt := s.count(`SELECT count(*) FROM payments WHERE order_id = ?`, orderID); cnt != 1 {
			t.Fatalf("Coinbase 收款数应为 1，实际 %d", cnt)
		}
		s.assertLedgerBalanced()
	})

	t.Run("coinpayments_bad_sig_amount_currency_and_completed_dup", func(t *testing.T) {
		var cpAmount, cpCurrency atomic.Value
		cpAmount.Store("10.00")
		cpCurrency.Store("CNY")
		var lastOTN atomic.Value
		lastOTN.Store("")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/currencies") {
				_, _ = w.Write([]byte(`[{"id":"1001","type":"fiat","symbol":"CNY"}]`))
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == "/api/v2/merchant/invoices" {
				var req map[string]any
				_ = json.NewDecoder(r.Body).Decode(&req)
				otn, _ := req["invoiceId"].(string)
				lastOTN.Store(otn)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"invoices": []map[string]any{{
						"id": "CP-" + otn, "link": "https://pay.example.test/l", "checkoutLink": "https://pay.example.test/c/" + otn,
					}},
				})
				return
			}
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/merchant/invoices/") {
				invID := strings.TrimPrefix(r.URL.Path, "/api/v2/merchant/invoices/")
				otn, _ := lastOTN.Load().(string)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": invID, "invoiceId": otn, "status": "completed",
					"amount":   map[string]string{"total": cpAmount.Load().(string)},
					"currency": map[string]string{"symbol": cpCurrency.Load().(string)},
					"payments": []any{},
				})
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		const (
			cpClientID = "CPCLIENT1"
			cpSecret   = "cp-client-secret"
			notifyDom  = "https://pay-cb.example.test"
		)
		code := s.sealAndInsertProvider("coinpayments", srv.URL, cpClientID, cpSecret, "", notifyDom)
		_, tok := s.user()
		orderID, otn := s.buyAndPay(tok, planID, priceID, code)
		invID := "CP-" + otn
		notifyURL := notifyDom + "/v1/webhooks/payments/" + code
		whBody, _ := json.Marshal(map[string]any{
			"id": 1, "type": "InvoiceCompleted", "invoice": map[string]string{"id": invID, "invoiceId": otn},
		})
		ts := time.Now().UTC().Format("2006-01-02T15:04:05")
		sig := coinpaymentsSig(cpSecret, http.MethodPost, notifyURL, cpClientID, ts, whBody)
		validHdr := map[string]string{
			"X-CoinPayments-Client":    cpClientID,
			"X-CoinPayments-Timestamp": ts,
			"X-CoinPayments-Signature": sig,
		}

		// 坏签名
		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), map[string]string{
			"X-CoinPayments-Client": cpClientID, "X-CoinPayments-Timestamp": ts, "X-CoinPayments-Signature": "AAAA",
		})
		// 币种不符
		cpCurrency.Store("USD")
		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), validHdr)
		cpCurrency.Store("CNY")
		// 金额不符
		cpAmount.Store("2.00")
		s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), validHdr)
		cpAmount.Store("10.00")

		var ordSt string
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &ordSt)
		if ordSt == "paid" || ordSt == "fulfilled" {
			t.Fatalf("CoinPayments 异常场景后不应已付，实际 %s", ordSt)
		}

		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.do(s.pub, http.MethodPost, "/v1/webhooks/payments/"+code, string(whBody), validHdr)
			}()
		}
		wg.Wait()
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &ordSt)
		if ordSt != "fulfilled" {
			t.Fatalf("CoinPayments 合法回调后应 fulfilled，实际 %s", ordSt)
		}
		if cnt := s.count(`SELECT count(*) FROM payments WHERE order_id = ?`, orderID); cnt != 1 {
			t.Fatalf("CoinPayments 收款数应为 1，实际 %d", cnt)
		}
		s.assertLedgerBalanced()
	})
}

// TestMoneyDeepHuntBalanceAndCancelConcurrency 验证余额并发双花与取消/回调竞态：
// 1. 用户恰好 1200 分余额，8 并发全额余额下单 1200 分套餐：至多 1 单成功，余额永不为负，账本借贷相等；
// 2. 8 轮订单取消 vs 易支付回调并发竞态：结果终态合法且账本借贷相等。
func TestMoneyDeepHuntBalanceAndCancelConcurrency(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntMoneyTables...)
	gw := newFakeGateway(t)
	code := s.epayProvider(gw.srv.URL)
	planID, priceID := s.plan(1200)
	adminID, adminTok := s.admin()

	// 先通过礼品卡模板 + 生码给用户真实入账 1200 分余额
	tplSt, tplBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/gift-cards",
		`{"name":"余额测试卡","type":"general","status":"active","rewards":{"balance":1200}}`)
	if tplSt != http.StatusOK && tplSt != http.StatusCreated {
		t.Fatalf("建礼品卡模板 %d %s", tplSt, tplBody)
	}
	tplResp := decode[struct {
		Template struct {
			ID string `json:"id"`
		} `json:"template"`
	}](t, tplBody)
	genSt, genBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/gift-cards/"+tplResp.Template.ID+"/codes",
		`{"count":1,"prefix":"BAL"}`)
	if genSt != http.StatusOK && genSt != http.StatusCreated {
		t.Fatalf("生码 %d %s", genSt, genBody)
	}
	genResp := decode[struct {
		Sample []string `json:"sample"`
	}](t, genBody)
	if len(genResp.Sample) == 0 {
		t.Fatalf("未拿到礼品卡明文样例: %s", genBody)
	}
	_, tok := s.user()
	redSt, redBody := s.api(s.pub, tok, http.MethodPost, "/v1/gift-cards/redeem", `{"code":"`+genResp.Sample[0]+`"}`)
	if redSt != http.StatusOK {
		t.Fatalf("兑换余额卡 %d %s", redSt, redBody)
	}
	_ = adminID

	// 1. 8 并发使用全部 1200 分余额下单
	var okOrders atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, _ := s.api(s.pub, tok, http.MethodPost, "/v1/orders",
				fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","new_copy":true,"label":"bal-%d","use_balance":1200}`, planID, priceID, idx))
			if st == http.StatusCreated || st == http.StatusOK {
				okOrders.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if okOrders.Load() != 1 {
		t.Fatalf("1200 分余额 8 并发全额下单，只应有 1 单成功，实际 %d", okOrders.Load())
	}
	balSt, balBody := s.api(s.pub, tok, http.MethodGet, "/v1/me/balance", "")
	if balSt != http.StatusOK {
		t.Fatalf("查询余额 %d %s", balSt, balBody)
	}
	bal := decode[struct {
		Balance int64 `json:"balance"`
	}](t, balBody).Balance
	if bal != 0 {
		t.Fatalf("用户余额应精确扣到 0，实际 %d 分", bal)
	}
	s.assertLedgerBalanced()

	// 2. 取消订单 vs 支付回调并发竞态（8 轮）
	_, tok2 := s.user()
	for round := range 8 {
		orderID, otn := s.buyAndPay(tok2, planID, priceID, code)
		var rwg sync.WaitGroup
		rwg.Add(2)
		go func() {
			defer rwg.Done()
			s.api(s.pub, tok2, http.MethodPost, "/v1/orders/"+orderID.String()+"/cancel", `{}`)
		}()
		go func() {
			defer rwg.Done()
			s.epayCallback(code, fmt.Sprintf("EP-RACE-%d", round), otn, 1200)
		}()
		rwg.Wait()
		var st string
		s.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &st)
		if st != "cancelled" && st != "fulfilled" {
			t.Fatalf("第 %d 轮取消/回调竞态终态非法: %s", round, st)
		}
		s.assertLedgerBalanced()
	}
}

// TestMoneyDeepHuntGiftCardPromoCommissionConcurrency 验证礼品卡、限量优惠券与分销佣金提现/转余额并发：
func TestMoneyDeepHuntGiftCardPromoCommissionConcurrency(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntMoneyTables...)
	gw := newFakeGateway(t)
	code := s.epayProvider(gw.srv.URL)
	planID, priceID := s.plan(2000)
	adminID, adminTok := s.admin()

	// 1. 礼品卡单码 8 人同时抢兑：只能 1 人成功
	tplSt, tplBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/gift-cards",
		`{"name":"并发抢兑卡","type":"general","status":"active","rewards":{"balance":500}}`)
	if tplSt != http.StatusOK && tplSt != http.StatusCreated {
		t.Fatalf("建礼品卡模板 %d %s", tplSt, tplBody)
	}
	tplID := decode[struct {
		Template struct {
			ID string `json:"id"`
		} `json:"template"`
	}](t, tplBody).Template.ID
	genSt, genBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/gift-cards/"+tplID+"/codes", `{"count":1,"prefix":"RACE"}`)
	if genSt != http.StatusOK && genSt != http.StatusCreated {
		t.Fatalf("生码 %d %s", genSt, genBody)
	}
	genCard := decode[struct {
		Sample []string `json:"sample"`
	}](t, genBody)
	if len(genCard.Sample) == 0 {
		t.Fatalf("未拿到抢兑卡明文样例: %s", genBody)
	}
	cardCode := genCard.Sample[0]

	tokens := make([]string, 8)
	for i := range tokens {
		_, tokens[i] = s.user()
	}
	var gcWins atomic.Int32
	var wg sync.WaitGroup
	for i := range tokens {
		wg.Add(1)
		go func(tok string) {
			defer wg.Done()
			st, _ := s.api(s.pub, tok, http.MethodPost, "/v1/gift-cards/redeem", `{"code":"`+cardCode+`"}`)
			if st == http.StatusOK {
				gcWins.Add(1)
			}
		}(tokens[i])
	}
	wg.Wait()
	if gcWins.Load() != 1 {
		t.Fatalf("同一礼品卡码 8 人并发抢兑应只成功 1 人，实际 %d", gcWins.Load())
	}
	if n := s.count(`SELECT count(*) FROM gift_card_redemptions`); n != 1 {
		t.Fatalf("gift_card_redemptions 应为 1，实际 %d", n)
	}

	// 2. 限量优惠券（max_redemptions=2）8 人并发抢用 + 撤单释放再抢
	cpSt, cpBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/coupons",
		`{"code":"LIM2","name":"限量两张","discount_type":"fixed","discount_value":500,"max_redemptions":2}`)
	if cpSt != http.StatusOK {
		t.Fatalf("建限量券 %d %s", cpSt, cpBody)
	}
	var promoWins atomic.Int32
	orderIDs := make([]string, len(tokens))
	for i := range tokens {
		wg.Add(1)
		go func(idx int, tok string) {
			defer wg.Done()
			st, body := s.api(s.pub, tok, http.MethodPost, "/v1/orders",
				fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","new_copy":true,"label":"promo-%d","coupon_code":"LIM2"}`, planID, priceID, idx))
			if st == http.StatusCreated || st == http.StatusOK {
				promoWins.Add(1)
				orderIDs[idx] = decode[struct {
					OrderID string `json:"order_id"`
				}](t, body).OrderID
			}
		}(i, tokens[i])
	}
	wg.Wait()
	if promoWins.Load() != 2 {
		t.Fatalf("max_redemptions=2 优惠券 8 人并发抢用应成功 2 人，实际 %d", promoWins.Load())
	}
	// 撤掉其中一单释放名额，第 3 个还没中奖的用户能成功用上这张券
	var released bool
	for _, oid := range orderIDs {
		if oid == "" {
			continue
		}
		for idx := range orderIDs {
			if orderIDs[idx] == oid {
				st, body := s.api(s.pub, tokens[idx], http.MethodPost, "/v1/orders/"+oid+"/cancel", `{}`)
				if st != http.StatusOK {
					t.Fatalf("撤单释放优惠券名额失败 %d %s", st, body)
				}
				released = true
				break
			}
		}
		if released {
			break
		}
	}
	if !released {
		t.Fatal("未找到可取消的占券订单")
	}
	for idx := range orderIDs {
		if orderIDs[idx] == "" {
			st, body := s.api(s.pub, tokens[idx], http.MethodPost, "/v1/orders",
				fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","new_copy":true,"label":"promo-after","coupon_code":"LIM2"}`, planID, priceID))
			if st != http.StatusCreated && st != http.StatusOK {
				t.Fatalf("撤单释放后应可再抢用限量券 %d %s", st, body)
			}
			break
		}
	}

	// 3. 分销佣金：解冻 + 8 并发提现与转余额互斥防超支
	cfgSt, cfgBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/commission/config",
		`{"rate_percent":20,"freeze_days":0,"min_withdraw":100,"withdraw_enabled":true,"withdraw_methods":["alipay"]}`)
	if cfgSt != http.StatusOK {
		t.Fatalf("设置分销参数 %d %s", cfgSt, cfgBody)
	}
	refID, refTok := s.user()
	buyID, buyTok := s.user()
	s.exec(`INSERT INTO referrals (referee_user_id, referrer_user_id) VALUES (?, ?)`, buyID, refID)
	oID, otn := s.buyAndPay(buyTok, planID, priceID, code)
	if st, body := s.epayCallback(code, "EP-COMM-1", otn, 2000); st != http.StatusOK || body != "success" {
		t.Fatalf("佣金测试订单付款失败 %d %s", st, body)
	}
	_ = oID
	// 若同 IP 风控触发人工复核，走真后台复核接口通过
	var entryID string
	var needReview bool
	s.scan(`SELECT id::text, review_required FROM commission_entries WHERE referrer_user_id = ? LIMIT 1`, []any{refID}, &entryID, &needReview)
	if needReview {
		rvSt, rvBody := s.api(s.adm, adminTok, http.MethodPost, "/v1/commission/entries/"+entryID+"/review", `{"action":"approve"}`)
		if rvSt != http.StatusOK {
			t.Fatalf("复核佣金条目失败 %d %s", rvSt, rvBody)
		}
	}
	s.exec(`UPDATE commission_entries SET frozen_until = now() - interval '1 minute' WHERE referrer_user_id = ?`, refID)
	stats, err := s.svc.commission.SettleDue(asAdmin(adminID), 100)
	if err != nil {
		t.Fatalf("SettleDue: %v", err)
	}
	mcSt, mcBody := s.api(s.pub, refTok, http.MethodGet, "/v1/me/commission", "")
	t.Logf("commission SettleDue=%+v me=%d %s", stats, mcSt, mcBody)
	// 当前可用佣金 2000 * 20% = 400 分；同时 4 并发申请提现 300 分 + 4 并发转余额 300 分
	var wdWins, trWins atomic.Int32
	var firstErr atomic.Value
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				st, body := s.api(s.pub, refTok, http.MethodPost, "/v1/me/withdrawals",
					`{"amount":300,"method":"alipay","payout_detail":"test@alipay.com"}`)
				if st == http.StatusCreated || st == http.StatusOK {
					wdWins.Add(1)
				} else {
					firstErr.CompareAndSwap(nil, fmt.Sprintf("wd %d %s", st, body))
				}
			} else {
				st, body := s.api(s.pub, refTok, http.MethodPost, "/v1/me/commission/transfer", `{"amount":300}`)
				if st == http.StatusOK {
					trWins.Add(1)
				} else {
					firstErr.CompareAndSwap(nil, fmt.Sprintf("tr %d %s", st, body))
				}
			}
		}(i)
	}
	wg.Wait()
	if wdWins.Load() > 1 {
		t.Fatalf("同一用户并发提现只能有 <=1 笔在途，实际 %d", wdWins.Load())
	}
	if wdWins.Load()+trWins.Load() != 1 {
		t.Fatalf("400 分可用佣金同时提 300 与转 300，只能成交 1 笔，实际 提现=%d 转余额=%d firstErr=%v", wdWins.Load(), trWins.Load(), firstErr.Load())
	}
	s.assertLedgerBalanced()
}
