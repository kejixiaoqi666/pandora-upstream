package app

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap/zaptest"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	"github.com/aegispanel/aegis/internal/module/payment/provider/epay"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

var deepHuntBillingTables = append(append([]string(nil), deepHuntWorkerTables...),
	"plan_boosts", "node_product_prices", "order_node_periods",
	"commission_transfers", "commission_forfeitures",
	"purged_identities", "subscription_fetch_log", "guard_events",
	"subscription_domains", "subscription_domain_groups",
)

func (s *stack) userWithIP(ip string) (uuid.UUID, string) {
	s.t.Helper()
	email := "b2-" + randHex(12) + "@example.test"
	u, err := s.svc.identity.CreateUser(context.Background(), email, testPass)
	if err != nil {
		s.t.Fatal(err)
	}
	code, resp := s.do(s.pub, http.MethodPost, "/v1/auth/login",
		fmt.Sprintf(`{"email":"%s","password":"%s"}`, email, testPass),
		map[string]string{"X-Real-IP": ip})
	if code != http.StatusOK {
		s.t.Fatalf("login %s (%s): %d %s", email, ip, code, resp)
	}
	tok := decode[struct {
		AccessToken string `json:"access_token"`
	}](s.t, resp).AccessToken
	return u.ID, tok
}

func (s *stack) assertNoNegativeUserLedger() {
	s.t.Helper()
	type neg struct {
		AccountType string `gorm:"column:account_type"`
		OwnerUserID string `gorm:"column:owner_user_id"`
		Balance     string `gorm:"column:balance"`
	}
	var bad []neg
	if err := s.db.Conn(context.Background()).Raw(`
		SELECT account_type, owner_user_id::text AS owner_user_id, balance::text AS balance
		FROM ledger_accounts
		WHERE owner_user_id IS NOT NULL AND balance < 0`).Scan(&bad).Error; err != nil {
		s.t.Fatalf("query negative user ledger: %v", err)
	}
	if len(bad) > 0 {
		s.t.Fatalf("found negative user ledger account(s): %+v", bad)
	}
}

func (s *stack) enableSwitch(admTok, code string) {
	s.t.Helper()
	st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/switches/"+code, `{"enabled":true,"reason":"测试开启开关"}`)
	if st != http.StatusOK {
		s.t.Fatalf("enable switch %s: %d %s", code, st, b)
	}
}

func (s *stack) oneTimePlanWithServingNode(unitCents int64) (planID, priceID uuid.UUID) {
	s.t.Helper()
	var versionID uuid.UUID
	s.scan(`INSERT INTO plans (code, name, kind, allow_renewal, allow_upgrade) VALUES (?, ?, 'one_time', false, true) RETURNING id`,
		[]any{"ot-" + randHex(10), "一次性套餐-" + randHex(4)}, &planID)
	s.scan(`INSERT INTO plan_versions (plan_id, version, max_devices) VALUES (?, 1, 3) RETURNING id`, []any{planID}, &versionID)
	s.exec(`INSERT INTO quota_definitions (plan_version_id, metric, period, limit_value) VALUES (?, 'traffic.bytes', 'total', ?)`,
		versionID, int64(50)<<30)
	s.exec(`UPDATE plan_versions SET status = 'published', frozen_at = now() WHERE id = ?`, versionID)
	s.exec(`UPDATE plans SET status = 'active', current_version_id = ? WHERE id = ?`, versionID, planID)
	s.scan(`INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count) VALUES (?, 'one_time', ?, 'one_time', 1) RETURNING id`,
		[]any{planID, money.FromCents(unitCents)}, &priceID)

	poolID := uuid.Must(uuid.NewV7())
	srvID := uuid.Must(uuid.NewV7())
	nodeID := uuid.Must(uuid.NewV7())
	s.exec(`INSERT INTO node_pools (id, code, name) VALUES (?, ?, '一次性池')`, poolID, "ot-pool-"+randHex(4))
	s.exec(`INSERT INTO servers (id, name, hostname, status, last_heartbeat_at) VALUES (?, ?, 'ot-live.test', 'ready', now())`,
		srvID, "ot-srv-"+randHex(4))
	s.exec(`INSERT INTO nodes (id, name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4, protocol_schema_version, protocol_config)
		VALUES (?, ?, '一次性节点', ?, 'active', 'vless', 'ot-live.test', 24101, 'tcp', 1, '{}'::jsonb)`,
		nodeID, "ot-node-"+randHex(4), srvID)
	s.exec(`INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?)`, nodeID, poolID)
	s.exec(`INSERT INTO plan_node_pools (plan_id, pool_id) VALUES (?, ?)`, planID, poolID)
	return planID, priceID
}

func (s *stack) nodeProductForSale(unitCents int64) (nodeID, prodID, priceID uuid.UUID) {
	s.t.Helper()
	srvID := uuid.Must(uuid.NewV7())
	nodeID = uuid.Must(uuid.NewV7())
	s.exec(`INSERT INTO servers (id, name, hostname, status, last_heartbeat_at) VALUES (?, ?, 'np-live.test', 'ready', now())`,
		srvID, "np-srv-"+randHex(4))
	s.exec(`INSERT INTO nodes (id, name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4, protocol_schema_version, protocol_config)
		VALUES (?, ?, '独享测试节点', ?, 'active', 'vless', 'np-live.test', 24102, 'tcp', 1, '{}'::jsonb)`,
		nodeID, "np-node-"+randHex(4), srvID)
	s.scan(`INSERT INTO node_products (node_id, name, status) VALUES (?, '独立节点商品-'||?, 'active') RETURNING id`,
		[]any{nodeID, randHex(4)}, &prodID)
	s.scan(`INSERT INTO node_product_prices (product_id, billing_interval, interval_count, unit_amount) VALUES (?, 'month', 1, ?) RETURNING id`,
		[]any{prodID, money.FromCents(unitCents)}, &priceID)
	return nodeID, prodID, priceID
}

// TestBillingAndPurgeDeepHunt 覆盖任务卡第 2 块：
// 1. 同一订阅并发 change-plan / boost / traffic-reset / renew / node-orders（零付余额 + 网关待付并发结算 + ExpireDue）；
// 2. 一次性套餐 stack vs change-plan vs terminate，以及分销订阅 destroy vs renew vs 首次拉取 activateOnFirstUse 并发；
// 3. 佣金已提现/已转余额花光后，发生换套餐退款 / 节点退市退款 / 单买节点空履约退款 / 分销销毁 / 推荐人注销，核对无负账、无漏扣回、账本与 integrity 干净；
// 4. 彻底删除 purge 拦截校验 + 与未付单/并发下单/并发拉订阅竞争，核对无 500、无死锁、无残留凭据或拉取日志、integrity 全干净。
func TestBillingAndPurgeDeepHunt(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntBillingTables...)

	admUID, admTok := s.admin()
	s.enableSwitch(admTok, settingssvc.SwitchReleaseTrafficBoost)
	s.enableSwitch(admTok, settingssvc.SwitchReleaseNodeShop)

	gw := newFakeGateway(t)
	epayCode := s.epayProvider(gw.srv.URL)

	// ---- 1) 同一订阅并发变更：change-plan + boost + traffic-reset + renew + node-orders ----
	t.Run("ConcurrentSubOpsChangeBoostResetNodeRenewAndExpire", func(t *testing.T) {
		planA, priceA := s.planWithServingNode(2000)
		planB, priceB := s.planWithServingNode(5000)
		s.exec(`UPDATE plans SET allow_upgrade = true, reset_price = 5.00, reset_limit = 3 WHERE id IN (?, ?)`, planA, planB)
		const boostBytes int64 = 20 << 30
		s.exec(`INSERT INTO plan_boosts (plan_id, traffic_bytes, price, sort) VALUES (?, ?, 3.00, 1)`, planA, boostBytes)
		_, _, nodePriceID := s.nodeProductForSale(1500)

		uID, uTok := s.user()
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+uID.String()+"/balance",
			`{"amount":50000,"reason":"并发变更压测充余额"}`); st != http.StatusOK {
			t.Fatalf("add balance: %d %s", st, b)
		}

		// 开通 Plan A 订阅（余额全抵当场履约）
		st, b := s.api(s.pub, uTok, http.MethodPost, "/v1/orders",
			fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","use_balance":2000,"new_copy":true}`, planA.String(), priceA.String()))
		if st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("create sub A: %d %s", st, b)
		}
		var subID uuid.UUID
		s.scan(`SELECT id FROM subscriptions WHERE user_id = ? AND status = 'active' LIMIT 1`, []any{uID}, &subID)
		// 记一点已用流量让 traffic-reset 有真实清零动作
		s.exec(`UPDATE quota_balances SET consumed = 1048576 WHERE subscription_id = ? AND metric = 'traffic.bytes'`, subID)

		// Phase A: 余额当场履约并发碰撞（change-plan / boost / traffic-reset / renew / node-order）
		start := make(chan struct{})
		var wg sync.WaitGroup
		var errs5xx atomic.Int64
		fire := func(name, path, payload string) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				code, resp := s.api(s.pub, uTok, http.MethodPost, path, payload)
				t.Logf("phaseA %s -> %d", name, code)
				if code >= 500 {
					errs5xx.Add(1)
					t.Errorf("phaseA %s returned %d: %s", name, code, resp)
				}
			}()
		}
		fire("change-plan", "/v1/me/subscriptions/"+subID.String()+"/change-plan",
			fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","use_balance":5000}`, planB.String(), priceB.String()))
		fire("boost", "/v1/me/subscriptions/"+subID.String()+"/boost",
			fmt.Sprintf(`{"boost_bytes":%d,"use_balance":300}`, boostBytes))
		fire("traffic-reset", "/v1/me/subscriptions/"+subID.String()+"/traffic-reset", `{"use_balance":500}`)
		fire("renew", "/v1/me/subscriptions/"+subID.String()+"/renew",
			fmt.Sprintf(`{"price_id":"%s","use_balance":2000}`, priceA.String()))
		fire("node-order", "/v1/me/node-orders",
			fmt.Sprintf(`{"price_id":"%s","subscription_id":"%s","use_balance":1500}`, nodePriceID.String(), subID.String()))
		close(start)
		wg.Wait()
		if errs5xx.Load() != 0 {
			t.Fatalf("phaseA saw %d 5xx responses", errs5xx.Load())
		}

		// Phase B: 在多轮新订阅上同时挂出待付的 change-plan + boost + traffic-reset + node-order，
		// 再并发网关回调结算 + subscription.ExpireDue（验证互撞时 ineligible 转挂账而不死锁/不 500、不破坏账本与巡检）
		for roundB := range 6 {
			u2, u2Tok := s.userWithIP(fmt.Sprintf("198.51.100.%d", 40+roundB))
			_, outInit := s.buyAndPay(u2Tok, planA, priceA, epayCode)
			if st, b := s.epayCallback(epayCode, fmt.Sprintf("TR-B2-INIT-%d", roundB), outInit, 2000); st != http.StatusOK {
				t.Fatalf("round %d init sub2: %d %s", roundB, st, b)
			}
			var sub2 uuid.UUID
			s.scan(`SELECT id FROM subscriptions WHERE user_id = ? AND status = 'active' LIMIT 1`, []any{u2}, &sub2)
			s.exec(`UPDATE quota_balances SET consumed = 2097152 WHERE subscription_id = ? AND metric = 'traffic.bytes'`, sub2)

			type pendingPay struct {
				name       string
				outTradeNo string
				cents      int64
			}
			createPendingAndPay := func(name, path, body string) pendingPay {
				st, resp := s.api(s.pub, u2Tok, http.MethodPost, path, body)
				if st != http.StatusCreated && st != http.StatusOK {
					t.Fatalf("round %d create pending %s: %d %s", roundB, name, st, resp)
				}
				got := decode[struct {
					OrderID string `json:"order_id"`
					Payable int64  `json:"payable_amount"`
				}](t, resp)
				stP, respP := s.api(s.pub, u2Tok, http.MethodPost, "/v1/orders/"+got.OrderID+"/pay", `{"provider":"`+epayCode+`"}`)
				if stP != http.StatusCreated {
					t.Fatalf("round %d pay pending %s: %d %s", roundB, name, stP, respP)
				}
				var otn string
				s.scan(`SELECT out_trade_no FROM payment_intents WHERE order_id = ? ORDER BY created_at DESC LIMIT 1`, []any{uuid.MustParse(got.OrderID)}, &otn)
				return pendingPay{name: name, outTradeNo: otn, cents: got.Payable}
			}

			pChange := createPendingAndPay("change-plan", "/v1/me/subscriptions/"+sub2.String()+"/change-plan",
				fmt.Sprintf(`{"plan_id":"%s","price_id":"%s"}`, planB.String(), priceB.String()))
			pBoost := createPendingAndPay("boost", "/v1/me/subscriptions/"+sub2.String()+"/boost",
				fmt.Sprintf(`{"boost_bytes":%d}`, boostBytes))
			pReset := createPendingAndPay("traffic-reset", "/v1/me/subscriptions/"+sub2.String()+"/traffic-reset", `{}`)
			pNode := createPendingAndPay("node-order", "/v1/me/node-orders",
				fmt.Sprintf(`{"price_id":"%s","subscription_id":"%s"}`, nodePriceID.String(), sub2.String()))

			startB := make(chan struct{})
			var wgB sync.WaitGroup
			var webhookFails atomic.Int64
			whLog := zaptest.NewLogger(t)
			for i, pp := range []pendingPay{pChange, pBoost, pReset, pNode} {
				i, pp := i, pp
				wgB.Add(1)
				go func() {
					defer wgB.Done()
					<-startB
					params := map[string]string{
						"pid": testEpayPID, "trade_no": fmt.Sprintf("TR-B2-RACE-%d-%d", roundB, i),
						"out_trade_no": pp.outTradeNo, "type": "alipay",
						"name": "测试订单", "money": money.FormatProvider(money.FromCents(pp.cents)), "trade_status": "TRADE_SUCCESS",
					}
					params["sign"] = epay.Sign(params, testEpayKey)
					params["sign_type"] = "MD5"
					q := url.Values{}
					for k, v := range params {
						q.Set(k, v)
					}
					ack, err := s.svc.payment.HandleWebhook(plog.With(context.Background(), whLog), epayCode, provider.Inbound{Method: http.MethodGet, Query: q})
					t.Logf("phaseB round %d settle %s -> status=%d body=%s err=%v", roundB, pp.name, ack.HTTPStatus, string(ack.Body), err)
					if err != nil || ack.HTTPStatus >= 500 || strings.TrimSpace(string(ack.Body)) != "success" {
						webhookFails.Add(1)
						t.Errorf("phaseB round %d settle %s failed: status=%d body=%s err=%v", roundB, pp.name, ack.HTTPStatus, string(ack.Body), err)
					}
				}()
			}
			wgB.Add(1)
			go func() {
				defer wgB.Done()
				<-startB
				if _, err := s.svc.sub.ExpireDue(context.Background()); err != nil {
					t.Errorf("ExpireDue err: %v", err)
				}
			}()
			close(startB)
			wgB.Wait()
			if webhookFails.Load() != 0 {
				t.Fatalf("phaseB round %d had %d failed payment webhook settlement(s) under concurrency", roundB, webhookFails.Load())
			}
		}

		s.assertNoNegativeUserLedger()
		s.assertLedgerBalanced()
		s.assertIntegrityClean()
	})

	// ---- 2) 一次性套餐 stack vs change-plan vs terminate，以及分销 destroy vs renew vs 首次拉取 ----
	t.Run("OneTimeStackChangeAndResellerDestroyRenewPullRaces", func(t *testing.T) {
		otPlan1, otPrice1 := s.oneTimePlanWithServingNode(1500)
		otPlan2, otPrice2 := s.oneTimePlanWithServingNode(3000)

		uID, uTok := s.user()
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+uID.String()+"/balance",
			`{"amount":20000,"reason":"一次性压测充余额"}`); st != http.StatusOK {
			t.Fatalf("add bal: %d %s", st, b)
		}
		st, b := s.api(s.pub, uTok, http.MethodPost, "/v1/orders",
			fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","use_balance":1500,"new_copy":true}`, otPlan1.String(), otPrice1.String()))
		if st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("buy ot1: %d %s", st, b)
		}
		var otSub uuid.UUID
		s.scan(`SELECT id FROM subscriptions WHERE user_id = ? AND status = 'active' LIMIT 1`, []any{uID}, &otSub)

		start := make(chan struct{})
		var wg sync.WaitGroup
		var errs5xx atomic.Int64
		runOp := func(name string, eng *http.Handler, fn func() (int, string)) {
			_ = eng
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				code, resp := fn()
				t.Logf("onetime %s -> %d", name, code)
				if code >= 500 {
					errs5xx.Add(1)
					t.Errorf("onetime %s returned %d: %s", name, code, resp)
				}
			}()
		}
		runOp("stack-1", nil, func() (int, string) {
			return s.api(s.pub, uTok, http.MethodPost, "/v1/me/subscriptions/"+otSub.String()+"/stack", `{"use_balance":1500}`)
		})
		runOp("stack-2", nil, func() (int, string) {
			return s.api(s.pub, uTok, http.MethodPost, "/v1/me/subscriptions/"+otSub.String()+"/stack", `{"use_balance":1500}`)
		})
		runOp("change-plan", nil, func() (int, string) {
			return s.api(s.pub, uTok, http.MethodPost, "/v1/me/subscriptions/"+otSub.String()+"/change-plan",
				fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","use_balance":3000}`, otPlan2.String(), otPrice2.String()))
		})
		runOp("admin-terminate", nil, func() (int, string) {
			return s.api(s.adm, admTok, http.MethodPost, "/v1/subscriptions/"+otSub.String()+"/terminate", `{"reason":"并发终止测试"}`)
		})
		close(start)
		wg.Wait()
		if errs5xx.Load() != 0 {
			t.Fatalf("onetime race saw %d 5xx", errs5xx.Load())
		}

		// 分销订阅：待激活（activation_pending=true）下并发 destroy ×2 + renew + 首次拉取（触发 activateOnFirstUse）
		rsPlan, rsPrice := s.planWithServingNode(2000)
		resellerUID, resellerTok := s.user()
		s.exec(`INSERT INTO resellers(user_id) VALUES (?)`, resellerUID)
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+resellerUID.String()+"/balance",
			`{"amount":20000,"reason":"分销并发测试充余额"}`); st != http.StatusOK {
			t.Fatalf("reseller bal: %d %s", st, b)
		}
		// 通过后台真实接口配置默认 + 分销域名组（刷新内存缓存）
		if st, b := s.api(s.adm, admTok, http.MethodPut, "/v1/subscription-domains",
			`{"groups":[{"name":"默认组","is_default":true,"domains":[{"base_url":"https://sub.example.test","weight":10}]},{"name":"分销测试组","is_reseller":true,"domains":[{"base_url":"https://rs-sub.example.test","weight":10}]}]}`); st != http.StatusOK {
			t.Fatalf("save subscription domains: %d %s", st, b)
		}
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/settings/reseller",
			`{"enabled":true,"discount_bp":2000,"daily_limit":50}`); st != http.StatusOK {
			t.Fatalf("enable reseller setting: %d %s", st, b)
		}
		stOpen, bOpen := s.api(s.pub, resellerTok, http.MethodPost, "/v1/me/reseller/open",
			fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","count":1,"labels":["rs-race-1"]}`, rsPlan.String(), rsPrice.String()))
		if stOpen != http.StatusCreated && stOpen != http.StatusOK {
			t.Fatalf("reseller open: %d %s", stOpen, bOpen)
		}
		var rsSub uuid.UUID
		s.scan(`SELECT id FROM subscriptions WHERE user_id = ? AND reseller = true ORDER BY created_at DESC LIMIT 1`, []any{resellerUID}, &rsSub)
		stRot, bRot := s.api(s.pub, resellerTok, http.MethodPost, "/v1/me/reseller/subscriptions/"+rsSub.String()+"/rotate", `{}`)
		if stRot != http.StatusOK {
			t.Fatalf("reseller rotate: %d %s", stRot, bRot)
		}
		rsLink := decode[struct {
			URL  string `json:"url"`
			Link string `json:"link"`
		}](t, bRot)
		rawLink := rsLink.URL
		if rawLink == "" {
			rawLink = rsLink.Link
		}
		rsParts := strings.Split(strings.TrimRight(rawLink, "/"), "/")
		if len(rsParts) < 2 {
			t.Fatalf("unexpected reseller link %q (body=%s)", rawLink, bRot)
		}
		prefix, plainTok := rsParts[len(rsParts)-2], rsParts[len(rsParts)-1]

		startR := make(chan struct{})
		var wgR sync.WaitGroup
		var destroyOK atomic.Int64
		for i := range 2 {
			i := i
			wgR.Add(1)
			go func() {
				defer wgR.Done()
				<-startR
				code, resp := s.api(s.pub, resellerTok, http.MethodPost, "/v1/me/reseller/subscriptions/"+rsSub.String()+"/destroy", `{}`)
				t.Logf("reseller destroy-%d -> %d %s", i, code, resp)
				if code >= 500 {
					t.Errorf("reseller destroy-%d returned %d: %s", i, code, resp)
				}
				if code == http.StatusOK {
					destroyOK.Add(1)
				}
			}()
		}
		wgR.Add(1)
		go func() {
			defer wgR.Done()
			<-startR
			code, resp := s.api(s.pub, resellerTok, http.MethodPost, "/v1/me/reseller/renew",
				fmt.Sprintf(`{"subscription_ids":["%s"],"price_id":"%s"}`, rsSub.String(), rsPrice.String()))
			t.Logf("reseller renew -> %d %s", code, resp)
			if code >= 500 {
				t.Errorf("reseller renew returned %d: %s", code, resp)
			}
		}()
		wgR.Add(1)
		go func() {
			defer wgR.Done()
			<-startR
			code, _ := s.do(s.pub, http.MethodGet, "/"+prefix+"/"+string(plainTok), "", map[string]string{
				"User-Agent": "clash-verge/1.7.0",
			})
			t.Logf("reseller first pull -> %d", code)
			if code >= 500 {
				t.Errorf("reseller first pull returned %d", code)
			}
		}()
		close(startR)
		wgR.Wait()

		if destroyOK.Load() != 1 {
			t.Fatalf("expected exactly 1 reseller destroy to succeed, got %d", destroyOK.Load())
		}
		if refunds := s.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'reseller_refund' AND source_id = ?`, rsSub); refunds > 1 {
			t.Fatalf("reseller sub refunded %d times (expected <=1)", refunds)
		}

		s.assertNoNegativeUserLedger()
		s.assertLedgerBalanced()
		s.assertIntegrityClean()
	})

	// ---- 3) 佣金已提现/转余额花光后的各类退款与节点退市 & 推荐人注销 ----
	t.Run("RefundWinddownDestroyAfterCommissionWithdrawnAndSpent", func(t *testing.T) {
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/commission/config",
			`{"rate_percent":20,"freeze_days":1,"min_withdraw":1000,"withdraw_enabled":true,"withdraw_methods":["alipay"]}`); st != http.StatusOK {
			t.Fatalf("set commission config: %d %s", st, b)
		}

		planExp, priceExp := s.planWithServingNode(10000)
		planCheap, priceCheap := s.planWithServingNode(1000)
		s.exec(`UPDATE plans SET allow_upgrade = true WHERE id IN (?, ?)`, planExp, planCheap)
		nodeID, _, nodePriceID := s.nodeProductForSale(5000)

		refUID, refTok := s.user()
		buyerUID, buyerTok := s.user()
		stInv, bInv := s.api(s.pub, refTok, http.MethodPost, "/v1/me/invite/codes", `{}`)
		if stInv != http.StatusCreated && stInv != http.StatusOK {
			t.Fatalf("invite code: %d %s", stInv, bInv)
		}
		invCode := decode[struct {
			Code string `json:"code"`
		}](t, bInv).Code
		s.exec(`INSERT INTO referrals (referrer_user_id, referee_user_id, invite_code_id)
			SELECT ?, ?, id FROM invite_codes WHERE code = ?`, refUID, buyerUID, invCode)

		// 1) 买家网关购入 10000 分套餐 -> 产生 2000 分佣金
		_, outSub := s.buyAndPay(buyerTok, planExp, priceExp, epayCode)
		if st, b := s.epayCallback(epayCode, "TR-CLAW-1", outSub, 10000); st != http.StatusOK {
			t.Fatalf("pay sub: %d %s", st, b)
		}
		var subID uuid.UUID
		s.scan(`SELECT id FROM subscriptions WHERE user_id = ? AND status = 'active' LIMIT 1`, []any{buyerUID}, &subID)

		// 2) 买家网关购入 5000 分独立节点 -> 产生 1000 分佣金
		stNO, bNO := s.api(s.pub, buyerTok, http.MethodPost, "/v1/me/node-orders",
			fmt.Sprintf(`{"price_id":"%s","subscription_id":"%s"}`, nodePriceID.String(), subID.String()))
		if stNO != http.StatusCreated && stNO != http.StatusOK {
			t.Fatalf("create node order: %d %s", stNO, bNO)
		}
		noID := decode[struct {
			OrderID string `json:"order_id"`
		}](t, bNO).OrderID
		if st, b := s.api(s.pub, buyerTok, http.MethodPost, "/v1/orders/"+noID+"/pay", `{"provider":"`+epayCode+`"}`); st != http.StatusCreated {
			t.Fatalf("pay node order: %d %s", st, b)
		}
		var outNode string
		s.scan(`SELECT out_trade_no FROM payment_intents WHERE order_id = ?`, []any{uuid.MustParse(noID)}, &outNode)
		if st, b := s.epayCallback(epayCode, "TR-CLAW-2", outNode, 5000); st != http.StatusOK {
			t.Fatalf("epay node: %d %s", st, b)
		}

		// 解冻全部 3000 分佣金到 refUID 的 user_commission_available
		s.exec(`UPDATE commission_entries SET frozen_until = now() - interval '1 hour', review_required = false, reviewed_by = ?, reviewed_at = now() WHERE referrer_user_id = ?`, admUID, refUID)
		if _, err := s.svc.commission.SettleDue(context.Background(), 50); err != nil {
			t.Fatalf("SettleDue: %v", err)
		}

		// 邀请人提现 1500 分并由管理员审批打款
		stW, bW := s.api(s.pub, refTok, http.MethodPost, "/v1/me/withdrawals",
			`{"amount":1500,"method":"alipay","payout_detail":"ref-alipay@example.test"}`)
		if stW != http.StatusCreated && stW != http.StatusOK {
			t.Fatalf("request withdrawal: %d %s", stW, bW)
		}
		wdID := decode[struct {
			ID string `json:"id"`
		}](t, bW).ID
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/withdrawals/"+wdID+"/review", `{"action":"approve"}`); st != http.StatusOK {
			t.Fatalf("approve withdrawal: %d %s", st, b)
		}
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/withdrawals/"+wdID+"/paid", `{"payout_reference":"PAYOUT-REF-1"}`); st != http.StatusOK {
			t.Fatalf("mark withdrawal paid: %d %s", st, b)
		}

		// 邀请人把剩余 1500 分转成余额并花光（买便宜套餐 1000 分 + 管理员调减 500 分 -> 余额彻底归 0）
		if st, b := s.api(s.pub, refTok, http.MethodPost, "/v1/me/commission/transfer", `{"amount":1500}`); st != http.StatusOK {
			t.Fatalf("transfer commission to balance: %d %s", st, b)
		}
		if st, b := s.api(s.pub, refTok, http.MethodPost, "/v1/orders",
			fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","use_balance":1000,"new_copy":true}`, planCheap.String(), priceCheap.String())); st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("referrer spend balance: %d %s", st, b)
		}
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+refUID.String()+"/balance",
			`{"amount":-500,"reason":"花光剩余余额压测"}`); st != http.StatusOK {
			t.Fatalf("zero referrer balance: %d %s", st, b)
		}

		// 现在佣金账户和余额账户均已为 0，触发 3 类退款：
		// (a) 买家降级换套餐产生 plan_change_refund
		if st, b := s.api(s.pub, buyerTok, http.MethodPost, "/v1/me/subscriptions/"+subID.String()+"/change-plan",
			fmt.Sprintf(`{"plan_id":"%s","price_id":"%s"}`, planCheap.String(), priceCheap.String())); st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("downgrade plan change: %d %s", st, b)
		}
		if n := s.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'plan_change_refund'`); n < 1 {
			t.Fatalf("expected plan_change_refund ledger txn, got %d", n)
		}

		// (b) 管理员删节点触发 WindDownNodeSales -> node_grant_refund
		sales, err := s.svc.order.PreviewNodeSales(context.Background(), nodeID)
		if err != nil {
			t.Fatalf("PreviewNodeSales: %v", err)
		}
		if !sales.RefundTotal.IsPositive() {
			t.Fatalf("expected positive node winddown refund, got %s", sales.RefundTotal)
		}
		var nodeRV int64
		s.scan(`SELECT row_version FROM nodes WHERE id = ?`, []any{nodeID}, &nodeRV)
		if st, b := s.do(s.adm, http.MethodDelete, "/v1/nodes/"+nodeID.String(),
			fmt.Sprintf(`{"row_version":%d,"reason":"节点退市退款测试","expected_refund":%d}`, nodeRV, money.MustCents(sales.RefundTotal)),
			map[string]string{
				"Authorization":   "Bearer " + admTok,
				"Idempotency-Key": uuid.NewString(),
			}); st != http.StatusOK {
			t.Fatalf("delete node winddown: %d %s", st, b)
		}
		if n := s.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'node_grant_refund'`); n < 1 {
			t.Fatalf("expected node_grant_refund ledger txn, got %d", n)
		}

		// (c) 单买节点空履约退款（node_purchase_refund）：下单后付款前后台改长期授权，
		// 付款结算同事务全额退回余额并把该单佣金标为「订单已退款，请作废」，管理员尝试通过必被拒（409），作废则成功冲回
		nodeID2, _, nodePriceID2 := s.nodeProductForSale(4000)
		stNO2, bNO2 := s.api(s.pub, buyerTok, http.MethodPost, "/v1/me/node-orders",
			fmt.Sprintf(`{"price_id":"%s","subscription_id":"%s"}`, nodePriceID2.String(), subID.String()))
		if stNO2 != http.StatusCreated && stNO2 != http.StatusOK {
			t.Fatalf("create node order 2: %d %s", stNO2, bNO2)
		}
		noID2 := decode[struct {
			OrderID string `json:"order_id"`
		}](t, bNO2).OrderID
		if st, b := s.api(s.pub, buyerTok, http.MethodPost, "/v1/orders/"+noID2+"/pay", `{"provider":"`+epayCode+`"}`); st != http.StatusCreated {
			t.Fatalf("pay node order 2: %d %s", st, b)
		}
		var outNode2 string
		s.scan(`SELECT out_trade_no FROM payment_intents WHERE order_id = ?`, []any{uuid.MustParse(noID2)}, &outNode2)
		// 付款前后台授予同一节点长期有效授权
		s.exec(`INSERT INTO node_grants (user_id, node_id, subscription_id, expires_at, created_by) VALUES (?, ?, ?, NULL, ?)`,
			buyerUID, nodeID2, subID, admUID)
		if st, b := s.epayCallback(epayCode, "TR-CLAW-3", outNode2, 4000); st != http.StatusOK {
			t.Fatalf("epay node 2 empty fulfil: %d %s", st, b)
		}
		if n := s.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'node_purchase_refund' AND source_id = ?`, uuid.MustParse(noID2)); n != 1 {
			t.Fatalf("expected 1 node_purchase_refund txn, got %d", n)
		}
		var flaggedEntry uuid.UUID
		s.scan(`SELECT id FROM commission_entries WHERE order_id = ? AND review_required = true`, []any{uuid.MustParse(noID2)}, &flaggedEntry)
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/commission/entries/"+flaggedEntry.String()+"/review",
			`{"action":"approve"}`); st != http.StatusConflict {
			t.Fatalf("approving refunded order commission should return 409, got %d %s", st, b)
		}
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/commission/entries/"+flaggedEntry.String()+"/review",
			`{"action":"void","reason":"订单已整单退回余额，按规程作废该笔佣金"}`); st != http.StatusOK {
			t.Fatalf("voiding refunded order commission failed: %d %s", st, b)
		}

		// (d) 推荐人此时已把所有佣金提走并花光，执行注销/彻底删除（先停掉他的便宜订阅）不应把余额或佣金扣负
		var refSub uuid.UUID
		s.scan(`SELECT id FROM subscriptions WHERE user_id = ? AND status = 'active' LIMIT 1`, []any{refUID}, &refSub)
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/subscriptions/"+refSub.String()+"/terminate", `{"reason":"注销前终止"}`); st != http.StatusOK {
			t.Fatalf("terminate ref sub: %d %s", st, b)
		}
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+refUID.String()+"/purge", `{"reason":"佣金提空后彻底删除测试"}`); st != http.StatusOK {
			t.Fatalf("purge referrer: %d %s", st, b)
		}

		var refBal, refAvail, refPend decimal.Decimal
		s.scan(`SELECT coalesce(sum(CASE WHEN account_type='user_balance' THEN balance ELSE 0 END),0),
			coalesce(sum(CASE WHEN account_type='user_commission_available' THEN balance ELSE 0 END),0),
			coalesce(sum(CASE WHEN account_type='user_commission_pending' THEN balance ELSE 0 END),0)
			FROM ledger_accounts WHERE owner_user_id = ?`, []any{refUID}, &refBal, &refAvail, &refPend)
		if !refBal.IsZero() || !refAvail.IsZero() || !refPend.IsZero() {
			t.Fatalf("purged referrer accounts not zero: bal=%s avail=%s pend=%s", refBal, refAvail, refPend)
		}

		s.assertNoNegativeUserLedger()
		s.assertLedgerBalanced()
		s.assertIntegrityClean()
	})

	// ---- 4) 彻底删除 purge 与未付单、生效订阅、并发下单、并发拉订阅竞争 ----
	t.Run("PurgeRacesWithPendingOrdersActiveSubsCheckoutAndSubPull", func(t *testing.T) {
		planP, priceP := s.planWithServingNode(1000)

		// 4a) 持有拦截校验：生效订阅挡 purge；有余额冻结的待付单挡 purge；无冻结待付单允许 purge 并自动取消待付单
		uActive, uActiveTok := s.userWithIP("198.51.100.11")
		_, outAct := s.buyAndPay(uActiveTok, planP, priceP, epayCode)
		if st, b := s.epayCallback(epayCode, "TR-PURGE-ACT", outAct, 1000); st != http.StatusOK {
			t.Fatalf("activate uActive: %d %s", st, b)
		}
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+uActive.String()+"/purge", `{"reason":"尝试删生效订阅账号"}`); st != http.StatusConflict {
			t.Fatalf("purge with active sub should return 409, got %d %s", st, b)
		}

		uHeld, uHeldTok := s.userWithIP("198.51.100.12")
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+uHeld.String()+"/balance", `{"amount":300,"reason":"冻结余额拦截测试"}`); st != http.StatusOK {
			t.Fatalf("add bal uHeld: %d %s", st, b)
		}
		if st, b := s.api(s.pub, uHeldTok, http.MethodPost, "/v1/orders",
			fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","use_balance":300,"new_copy":true}`, planP.String(), priceP.String())); st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("create held order: %d %s", st, b)
		}
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+uHeld.String()+"/purge", `{"reason":"尝试删冻结余额账号"}`); st != http.StatusConflict {
			t.Fatalf("purge with held balance should return 409, got %d %s", st, b)
		}

		// 无冻结待付单 -> purge 放行且自动取消待付单，后续网关回调必进人工挂账而非给已删账号加余额或开订阅
		uPend, uPendTok := s.userWithIP("198.51.100.13")
		pendOrderID, outPend := s.buyAndPay(uPendTok, planP, priceP, epayCode)
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+uPend.String()+"/purge", `{"reason":"带待付单彻底删除"}`); st != http.StatusOK {
			t.Fatalf("purge with unheld pending order: %d %s", st, b)
		}
		var cancelReason string
		s.scan(`SELECT coalesce(cancel_reason,'') FROM orders WHERE id = ?`, []any{pendOrderID}, &cancelReason)
		if cancelReason != "account_deleted" {
			t.Fatalf("expected pending order cancel_reason=account_deleted, got %q", cancelReason)
		}
		if st, b := s.epayCallback(epayCode, "TR-PURGE-LATE", outPend, 1000); st != http.StatusOK {
			t.Fatalf("late callback after purge: %d %s", st, b)
		}
		if n := s.count(`SELECT count(*) FROM subscriptions WHERE user_id = ? AND status = 'active'`, uPend); n != 0 {
			t.Fatalf("late callback opened %d sub(s) for purged user", n)
		}
		var uPendBal decimal.Decimal
		s.scan(`SELECT coalesce(sum(balance),0) FROM ledger_accounts WHERE owner_user_id = ? AND account_type = 'user_balance'`, []any{uPend}, &uPendBal)
		if !uPendBal.IsZero() {
			t.Fatalf("late callback credited purged user balance: %s", uPendBal)
		}

		// 4b) 彻底删除与并发下单、并发续费、并发拉取订阅同刻竞争（多轮加大命中窗口）
		for round := range 3 {
			uRace, uRaceTok := s.userWithIP(fmt.Sprintf("198.51.100.%d", 20+round))
			_, outR := s.buyAndPay(uRaceTok, planP, priceP, epayCode)
			if st, b := s.epayCallback(epayCode, fmt.Sprintf("TR-PURGE-R-%d", round), outR, 1000); st != http.StatusOK {
				t.Fatalf("round %d activate: %d %s", round, st, b)
			}
			var subR uuid.UUID
			s.scan(`SELECT id FROM subscriptions WHERE user_id = ? LIMIT 1`, []any{uRace}, &subR)
			stRot, bRot := s.api(s.pub, uRaceTok, http.MethodPost, "/v1/me/subscriptions/"+subR.String()+"/rotate", `{}`)
			if stRot != http.StatusOK {
				t.Fatalf("round %d rotate sub: %d %s", round, stRot, bRot)
			}
			rotResp := decode[struct {
				URL  string `json:"url"`
				Link string `json:"link"`
			}](t, bRot)
			rawLink := rotResp.URL
			if rawLink == "" {
				rawLink = rotResp.Link
			}
			parts := strings.Split(strings.TrimRight(rawLink, "/"), "/")
			if len(parts) < 2 {
				t.Fatalf("round %d unexpected link %q (body=%s)", round, rawLink, bRot)
			}
			prefix, plainTok := parts[len(parts)-2], parts[len(parts)-1]
			// 拨成刚过期但续费窗口未关（revivable）：此时可拉订阅（回过期提示）、可续费、且 purgeHoldings 无 live 订阅允许彻底删除
			s.exec(`UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '31 days', current_period_end = now() - interval '1 hour', renewal_closed_at = NULL WHERE id = ?`, subR)

			start := make(chan struct{})
			var wg sync.WaitGroup
			var purgeStatus atomic.Int64
			var errs5xx atomic.Int64

			// 管理员发起彻底删除
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				code, resp := s.api(s.adm, admTok, http.MethodPost, "/v1/users/"+uRace.String()+"/purge", `{"reason":"并发竞争彻底删除"}`)
				purgeStatus.Store(int64(code))
				if code != http.StatusOK && code != http.StatusConflict {
					errs5xx.Add(1)
					t.Errorf("round %d purge unexpected %d: %s", round, code, resp)
				}
			}()

			// 3 个并发下单 / 续费协程
			for i := range 2 {
				i := i
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					code, resp := s.api(s.pub, uRaceTok, http.MethodPost, "/v1/orders",
						fmt.Sprintf(`{"plan_id":"%s","price_id":"%s","new_copy":true}`, planP.String(), priceP.String()))
					if code >= 500 {
						errs5xx.Add(1)
						t.Errorf("round %d concurrent order-%d returned %d: %s", round, i, code, resp)
					}
				}()
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				code, resp := s.api(s.pub, uRaceTok, http.MethodPost, "/v1/me/subscriptions/"+subR.String()+"/renew",
					fmt.Sprintf(`{"price_id":"%s"}`, priceP.String()))
				if code >= 500 {
					errs5xx.Add(1)
					t.Errorf("round %d concurrent renew returned %d: %s", round, code, resp)
				}
			}()

			// 4 个并发订阅拉取协程
			for i := range 4 {
				i := i
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					code, _ := s.do(s.pub, http.MethodGet, "/"+prefix+"/"+string(plainTok), "", map[string]string{
						"User-Agent": "clash-verge/1.7.0",
					})
					if code >= 500 {
						errs5xx.Add(1)
						t.Errorf("round %d concurrent pull-%d returned %d", round, i, code)
					}
				}()
			}

			close(start)
			wg.Wait()

			if errs5xx.Load() != 0 {
				t.Fatalf("round %d saw %d 5xx responses", round, errs5xx.Load())
			}
			if purgeStatus.Load() != http.StatusOK {
				t.Fatalf("round %d expected purge 200, got %d", round, purgeStatus.Load())
			}

			// 彻底删除后：不能有任何 pending 订单、不能有任何凭据、后续拉取必 404
			if n := s.count(`SELECT count(*) FROM orders WHERE user_id = ? AND status IN ('pending_payment','paid')`, uRace); n != 0 {
				t.Fatalf("round %d purged user still has %d open order(s)", round, n)
			}
			if n := s.count(`SELECT count(*) FROM subscription_credentials WHERE subscription_id = ?`, subR); n != 0 {
				t.Fatalf("round %d purged user still has %d credential(s)", round, n)
			}
			if n := s.count(`SELECT count(*) FROM subscription_fetch_log WHERE subscription_id = ?`, subR); n != 0 {
				t.Fatalf("round %d purged user has %d leftover subscription_fetch_log row(s) after concurrent pull!", round, n)
			}
			if code, _ := s.do(s.pub, http.MethodGet, "/"+prefix+"/"+string(plainTok), "", map[string]string{"User-Agent": "clash-verge/1.7.0"}); code != http.StatusNotFound {
				t.Fatalf("round %d pull after purge returned %d (want 404)", round, code)
			}
		}

		// 释放 uHeld 的待付单以免留到下轮
		if _, err := s.svc.order.CancelUserPending(context.Background(), uHeld); err != nil {
			// CancelUserPending 需要 admin principal；用 HTTP 取消更干净
			var heldOrd uuid.UUID
			s.scan(`SELECT id FROM orders WHERE user_id = ? AND status = 'pending_payment' LIMIT 1`, []any{uHeld}, &heldOrd)
			_, _ = s.api(s.adm, admTok, http.MethodPost, "/v1/orders/"+heldOrd.String()+"/cancel", `{"reason":"清理压测待付单"}`)
		}

		s.assertNoNegativeUserLedger()
		s.assertLedgerBalanced()
		s.assertIntegrityClean()
	})
}
