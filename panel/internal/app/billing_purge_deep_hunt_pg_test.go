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

func (s *stack) nodeProductForSale(unitCents int64) (nodeID, prodID, priceID uuid.UUID) {
	s.t.Helper()
	srvID := uuid.Must(uuid.NewV7())
	nodeID = uuid.Must(uuid.NewV7())
	s.exec(`INSERT INTO servers (id, name, hostname, status, last_heartbeat_at) VALUES (?, ?, 'np-live.test', 'ready', now())`,
		srvID, "np-srv-"+randHex(12))
	s.exec(`INSERT INTO nodes (id, name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4, protocol_schema_version, protocol_config)
		VALUES (?, ?, '独享测试节点', ?, 'active', 'vless', 'np-live.test', 24102, 'tcp', 1, '{}'::jsonb)`,
		nodeID, "np-node-"+randHex(12), srvID)
	s.scan(`INSERT INTO node_products (node_id, name, status) VALUES (?, '独立节点商品-'||?, 'active') RETURNING id`,
		[]any{nodeID, randHex(12)}, &prodID)
	s.scan(`INSERT INTO node_product_prices (product_id, billing_interval, interval_count, unit_amount) VALUES (?, 'month', 1, ?) RETURNING id`,
		[]any{prodID, money.FromCents(unitCents)}, &priceID)
	return nodeID, prodID, priceID
}

// TestBillingAndPurgeDeepHunt 是 PR #196 引入修复的配套回归：同一订阅并发 change-plan / boost / traffic-reset / renew / node-orders
// （零付余额加网关待付并发结算加 ExpireDue），单买节点结算先锁订阅再记账，不死锁、账本与数据巡检干净（ea6213f40）。
func TestBillingAndPurgeDeepHunt(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntBillingTables...)

	_, admTok := s.admin()
	s.enableSwitch(admTok, settingssvc.SwitchReleaseTrafficBoost)
	s.enableSwitch(admTok, settingssvc.SwitchReleaseNodeShop)

	gw := newFakeGateway(t)
	epayCode := s.epayProvider(gw.srv.URL)

	// ---- 同一订阅并发变更：change-plan + boost + traffic-reset + renew + node-orders ----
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

}
