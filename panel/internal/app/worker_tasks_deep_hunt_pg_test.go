package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	notifyrepo "github.com/aegispanel/aegis/internal/module/notify/repo"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

var deepHuntWorkerTables = append(append([]string(nil), deepHuntIDORTables...),
	"announcements", "notification_deliveries", "notification_inbox", "notification_events",
	"notify_scan_cursors", "admin_alerts", "plugin_hooks", "plugin_hook_deliveries",
	"integrity_checks", "traffic_reset_logs",
	"node_pools", "node_pool_members", "plan_node_pools",
)

func (s *stack) assertIntegrityClean() {
	s.t.Helper()
	if err := s.svc.report.RunIntegrity(context.Background()); err != nil {
		s.t.Fatalf("RunIntegrity failed: %v", err)
	}
	type badRow struct {
		Code   string `gorm:"column:code"`
		Count  int64  `gorm:"column:count"`
		Sample string `gorm:"column:sample"`
	}
	var bad []badRow
	if err := s.db.Conn(context.Background()).Raw(
		`SELECT code, count, sample::text AS sample FROM integrity_checks WHERE count > 0 ORDER BY code`,
	).Scan(&bad).Error; err != nil {
		s.t.Fatalf("query integrity_checks: %v", err)
	}
	if len(bad) > 0 {
		s.t.Fatalf("integrity_checks reported violations: %+v", bad)
	}
}

func (s *stack) planWithServingNode(unitCents int64) (planID, priceID uuid.UUID) {
	s.t.Helper()
	planID, priceID = s.plan(unitCents)
	poolID := uuid.Must(uuid.NewV7())
	srvID := uuid.Must(uuid.NewV7())
	nodeID := uuid.Must(uuid.NewV7())
	s.exec(`INSERT INTO node_pools (id, code, name) VALUES (?, ?, '测试池')`, poolID, "wk-pool-"+randHex(4))
	s.exec(`INSERT INTO servers (id, name, hostname, status, last_heartbeat_at) VALUES (?, ?, 'wk-live.test', 'ready', now())`,
		srvID, "wk-live-srv-"+randHex(4))
	s.exec(`INSERT INTO nodes (id, name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4, protocol_schema_version, protocol_config)
		VALUES (?, ?, '在线节点', ?, 'active', 'vless', 'wk-live.test', 24099, 'tcp', 1, '{}'::jsonb)`,
		nodeID, "wk-live-node-"+randHex(4), srvID)
	s.exec(`INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?)`, nodeID, poolID)
	s.exec(`INSERT INTO plan_node_pools (plan_id, pool_id) VALUES (?, ?)`, planID, poolID)
	return planID, priceID
}

// TestWorkerTasksDeepHuntCommissionAndOrderRaces 验证：
// 1. 双/四 Worker 并发跑 commission.SettleDue（提现开启解冻 & 提现关闭自动转余额），不重复结算、不重复转余额、账本平衡；
// 2. 多轮 order.ExpireDue（双 Worker）与 epay 支付回调 / 管理员 mark-paid / 用户 cancel 同时到达，余额/优惠券/订阅/账本与 integrity 全一致。
func TestWorkerTasksDeepHuntCommissionAndOrderRaces(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntWorkerTables...)

	admUID, admTok := s.admin()
	gw := newFakeGateway(t)
	epayCode := s.epayProvider(gw.srv.URL)
	planID, priceID := s.planWithServingNode(1000)

	// ---- 1) Commission SettleDue（正常解冻 + 关闭提现自动转余额）并发重入 ----
	t.Run("DualWorkerCommissionSettleAndAutoTransfer", func(t *testing.T) {
		// 先配置佣金比例 20%，开启提现
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/commission/config",
			`{"rate_percent":20,"freeze_days":1,"withdraw_enabled":true}`); st != http.StatusOK {
			t.Fatalf("set commission config: %d %s", st, b)
		}

		refUID, refTok := s.user()
		stInv, bInv := s.api(s.pub, refTok, http.MethodPost, "/v1/me/invite/codes", `{}`)
		if stInv != http.StatusCreated && stInv != http.StatusOK {
			t.Fatalf("create invite code: %d %s", stInv, bInv)
		}
		invCode := decode[struct {
			Code string `json:"code"`
		}](t, bInv).Code

		// 受邀人购买 1000 分 -> 产生 200 分 pending 佣金
		buyer1, buyer1Tok := s.user()
		s.exec(`INSERT INTO referrals (referrer_user_id, referee_user_id, invite_code_id)
			SELECT ?, ?, id FROM invite_codes WHERE code = ?`, refUID, buyer1, invCode)
		_, out1 := s.buyAndPay(buyer1Tok, planID, priceID, epayCode)
		if st, b := s.epayCallback(epayCode, "TR-COMM-1", out1, 1000); st != http.StatusOK {
			t.Fatalf("epay buyer1: %d %s", st, b)
		}
		if n := s.count(`SELECT count(*) FROM commission_entries WHERE referrer_user_id = ? AND status = 'pending'`, refUID); n != 1 {
			t.Fatalf("expected 1 pending commission entry, got %d", n)
		}
		// 把冻结期拨回过去并按约束标记复核通过，使其满足自动解冻条件
		s.exec(`UPDATE commission_entries SET frozen_until = now() - interval '1 hour', review_required = false, reviewed_by = ?, reviewed_at = now() WHERE referrer_user_id = ?`, admUID, refUID)

		// 4 个 Worker 并发调用 SettleDue
		var settledTotal atomic.Int64
		var failedTotal atomic.Int64
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				st, err := s.svc.commission.SettleDue(context.Background(), 50)
				if err != nil {
					t.Errorf("SettleDue err: %v", err)
				}
				settledTotal.Add(int64(st.Settled))
				failedTotal.Add(int64(st.Failed))
			}()
		}
		close(start)
		wg.Wait()

		if settledTotal.Load() != 1 || failedTotal.Load() != 0 {
			t.Fatalf("expected settled=1 failed=0 across 4 concurrent workers, got settled=%d failed=%d",
				settledTotal.Load(), failedTotal.Load())
		}
		if n := s.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'commission_settled'`); n != 1 {
			t.Fatalf("expected 1 commission_settled ledger txn, got %d", n)
		}
		s.assertLedgerBalanced()

		// 切到关闭提现 -> 触发 autoTransferDue 自动转余额
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/commission/config",
			`{"withdraw_enabled":false}`); st != http.StatusOK {
			t.Fatalf("disable withdraw: %d %s", st, b)
		}
		buyer2, buyer2Tok := s.user()
		s.exec(`INSERT INTO referrals (referrer_user_id, referee_user_id, invite_code_id)
			SELECT ?, ?, id FROM invite_codes WHERE code = ?`, refUID, buyer2, invCode)
		_, out2 := s.buyAndPay(buyer2Tok, planID, priceID, epayCode)
		if st, b := s.epayCallback(epayCode, "TR-COMM-2", out2, 1000); st != http.StatusOK {
			t.Fatalf("epay buyer2: %d %s", st, b)
		}
		s.exec(`UPDATE commission_entries SET frozen_until = now() - interval '1 hour', review_required = false, reviewed_by = ?, reviewed_at = now() WHERE referrer_user_id = ? AND status = 'pending'`, admUID, refUID)

		var settled2, auto2, fail2 atomic.Int64
		start2 := make(chan struct{})
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start2
				st, err := s.svc.commission.SettleDue(context.Background(), 50)
				if err != nil {
					t.Errorf("SettleDue(auto) err: %v", err)
				}
				settled2.Add(int64(st.Settled))
				auto2.Add(int64(st.AutoTransferred))
				fail2.Add(int64(st.Failed))
			}()
		}
		close(start2)
		wg.Wait()

		if settled2.Load() != 1 || auto2.Load() != 1 || fail2.Load() != 0 {
			t.Fatalf("auto transfer concurrency: settled=%d auto=%d failed=%d (want 1, 1, 0)",
				settled2.Load(), auto2.Load(), fail2.Load())
		}
		if n := s.count(`SELECT count(*) FROM commission_transfers WHERE user_id = ?`, refUID); n != 1 {
			t.Fatalf("expected exactly 1 commission_transfers row, got %d", n)
		}
		var bal decimal.Decimal
		s.scan(`SELECT balance FROM ledger_accounts WHERE account_type = 'user_balance' AND owner_user_id = ?`, []any{refUID}, &bal)
		if !bal.Equal(decimal.NewFromInt(2)) { // 200 分 = 2.00 元
			t.Fatalf("expected auto-transferred balance 2.00, got %s", bal.StringFixed(2))
		}
		s.assertLedgerBalanced()
		s.assertIntegrityClean()
	})

	// ---- 2) Order ExpireDue（双 Worker）vs epay 回调 / mark-paid / 用户 cancel 同刻竞态 ----
	t.Run("OrderExpireDueVsWebhookMarkPaidAndCancel", func(t *testing.T) {
		for round := range 6 {
			uid, tok := s.user()
			// 给用户充 500 分余额（5.00 元）
			if st, b := s.api(s.adm, admTok, http.MethodPost, fmt.Sprintf("/v1/users/%s/balance", uid),
				`{"amount":500,"reason":"测试部分余额"}`); st != http.StatusOK && st != http.StatusCreated {
				t.Fatalf("round %d adjust balance: %d %s", round, st, b)
			}
			// 建 1 次限额优惠码（减 100 分 -> 原价 1000 - 100 = 900 -> 余额占 500 + 应付 400）
			cpCode := fmt.Sprintf("EXPRACE%d%s", round, randHex(3))
			if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/coupons", fmt.Sprintf(
				`{"code":"%s","name":"竞态券","discount_type":"fixed","discount_value":100,"max_redemptions":1}`, cpCode)); st != http.StatusCreated && st != http.StatusOK {
				t.Fatalf("round %d create coupon: %d %s", round, st, b)
			}

			// 下单并占用余额与优惠券
			stOrd, bOrd := s.api(s.pub, tok, http.MethodPost, "/v1/orders", fmt.Sprintf(
				`{"plan_id":"%s","price_id":"%s","coupon_code":"%s","use_balance":500}`, planID, priceID, cpCode))
			if stOrd != http.StatusCreated && stOrd != http.StatusOK {
				t.Fatalf("round %d create order: %d %s", round, stOrd, bOrd)
			}
			ord := decode[struct {
				ID      uuid.UUID `json:"order_id"`
				Payable int64     `json:"payable_amount"`
			}](t, bOrd)
			if ord.Payable != 400 {
				t.Fatalf("round %d expected payable=400, got %d (%s)", round, ord.Payable, bOrd)
			}

			// 发起支付意图拿 out_trade_no
			stPay, bPay := s.api(s.pub, tok, http.MethodPost, fmt.Sprintf("/v1/orders/%s/pay", ord.ID),
				fmt.Sprintf(`{"provider":"%s"}`, epayCode))
			if stPay != http.StatusOK && stPay != http.StatusCreated {
				t.Fatalf("round %d pay intent: %d %s", round, stPay, bPay)
			}
			var outTradeNo string
			s.scan(`SELECT out_trade_no FROM payment_intents WHERE order_id = ?`, []any{ord.ID}, &outTradeNo)

			// 将订单设为已过期（允许 ExpireDue 命中）
			s.exec(`UPDATE orders SET expires_at = now() - interval '2 minutes' WHERE id = ?`, ord.ID)

			start := make(chan struct{})
			var wg sync.WaitGroup
			// 2 个 ExpireDue worker
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, _ = s.svc.order.ExpireDue(context.Background(), 50)
				}()
			}
			// 奇数轮打管理员 mark-paid，偶数轮打 epay 支付回调
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if round%2 == 0 {
					_, _ = s.epayCallback(epayCode, fmt.Sprintf("TR-EXP-%d-%s", round, randHex(4)), outTradeNo, 400)
				} else {
					_, _ = s.api(s.adm, admTok, http.MethodPost, fmt.Sprintf("/v1/orders/%s/mark-paid", ord.ID),
						fmt.Sprintf(`{"reason":"竞态测试","reference":"REF-%d"}`, round))
				}
			}()
			// 用户自己点取消
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, _ = s.api(s.pub, tok, http.MethodPost, fmt.Sprintf("/v1/orders/%s/cancel", ord.ID), `{}`)
			}()
			close(start)
			wg.Wait()

			var status string
			s.scan(`SELECT status FROM orders WHERE id = ?`, []any{ord.ID}, &status)
			subs := s.count(`SELECT count(*) FROM subscriptions WHERE user_id = ? AND status = 'active'`, uid)
			var bal decimal.Decimal
			s.scan(`SELECT balance FROM ledger_accounts WHERE account_type = 'user_balance' AND owner_user_id = ?`, []any{uid}, &bal)
			if bal.IsNegative() {
				t.Fatalf("round %d user balance went negative: %s", round, bal.StringFixed(2))
			}
			switch status {
			case "paid", "fulfilled":
				if subs != 1 {
					t.Fatalf("round %d paid order must have 1 active sub, got %d", round, subs)
				}
				if !bal.IsZero() {
					t.Fatalf("round %d paid order must have 0 remaining balance, got %s", round, bal.StringFixed(2))
				}
			case "expired", "cancelled":
				if subs > 1 {
					t.Fatalf("round %d expired/cancelled order has %d active subs", round, subs)
				}
				// 余额应为退回的 5.00，或迟到付款自动转余额后 9.00，或迟到付款自动重买（subs=1, bal=0）
				if !bal.Equal(decimal.NewFromInt(5)) && !bal.Equal(decimal.NewFromInt(9)) && (subs != 1 || !bal.IsZero()) {
					t.Fatalf("round %d unexpected final balance=%s subs=%d status=%s", round, bal.StringFixed(2), subs, status)
				}
			default:
				t.Fatalf("round %d order stuck in non-terminal status %q", round, status)
			}
			s.assertLedgerBalanced()
		}
		s.assertIntegrityClean()
	})
}

// TestWorkerTasksDeepHuntSubscriptionResellerNotifyWebhook 验证：
// 1. 订阅到期 / 配额周期滚动 / 独立节点授权到期与流量清零 四 Worker 并发无双记日志；
// 2. 查单巡检 payment.ReconcileDue 四 Worker 并发仅查上游一次、不重复入账；
// 3. 分销到期清理 reseller.SweepExpiredAccounts 并发重入是否误报错/双记审计；
// 4. 定时公告发布 / notify.Scan / webhook.Dispatch 并发防重；
// 5. jobs.PurgeInBatches 取消截断与 notify_scan_cursors 游标单调性。
func TestWorkerTasksDeepHuntSubscriptionResellerNotifyWebhook(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntWorkerTables...)

	admUID, admTok := s.admin()
	planID, priceID := s.planWithServingNode(1000)

	// ---- 1) Subscription ExpireDue + RollQuotas + ExpireNodeGrants + RollGrantTraffic ----
	t.Run("DualWorkerSubExpireRollQuotaAndGrantTraffic", func(t *testing.T) {
		// 开两份真实付费订阅：sub1 到期；sub2 在役但配额周期已过（consumed = 5000）
		gw := newFakeGateway(t)
		epayCode := s.epayProvider(gw.srv.URL)

		u1, tok1 := s.user()
		_, out1 := s.buyAndPay(tok1, planID, priceID, epayCode)
		if st, b := s.epayCallback(epayCode, "TR-SUB-1", out1, 1000); st != http.StatusOK {
			t.Fatalf("pay sub1: %d %s", st, b)
		}
		var sub1 uuid.UUID
		s.scan(`SELECT id FROM subscriptions WHERE user_id = ?`, []any{u1}, &sub1)
		s.exec(`UPDATE subscriptions SET current_period_start = now() - interval '32 days', current_period_end = now() - interval '2 hours' WHERE id = ?`, sub1)

		u2, tok2 := s.user()
		_, out2 := s.buyAndPay(tok2, planID, priceID, epayCode)
		if st, b := s.epayCallback(epayCode, "TR-SUB-2", out2, 1000); st != http.StatusOK {
			t.Fatalf("pay sub2: %d %s", st, b)
		}
		var sub2 uuid.UUID
		s.scan(`SELECT id FROM subscriptions WHERE user_id = ?`, []any{u2}, &sub2)
		s.exec(`UPDATE quota_balances SET consumed = 5000, period_start = now() - interval '32 days', period_end = now() - interval '1 hour' WHERE subscription_id = ?`, sub2)

		// 建 1 台服务器 + 2 个节点 + 2 条独立节点授权（gExp 到期，gRoll 在役但流量周期到期）
		srvID := uuid.Must(uuid.NewV7())
		n1 := uuid.Must(uuid.NewV7())
		n2 := uuid.Must(uuid.NewV7())
		s.exec(`INSERT INTO servers (id, name, hostname, status, last_heartbeat_at) VALUES (?, 'wk-srv', 'wk-srv.test', 'ready', now())`, srvID)
		s.exec(`INSERT INTO nodes (id, name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4, protocol_schema_version, protocol_config)
			VALUES (?, 'wk-n1', 'WK1', ?, 'active', 'vless', 'wk1.test', 24101, 'tcp', 1, '{}'::jsonb),
			       (?, 'wk-n2', 'WK2', ?, 'active', 'vless', 'wk2.test', 24102, 'tcp', 1, '{}'::jsonb)`, n1, srvID, n2, srvID)
		gExp := uuid.Must(uuid.NewV7())
		gRoll := uuid.Must(uuid.NewV7())
		s.exec(`INSERT INTO node_grants (id, user_id, node_id, subscription_id, status, expires_at, created_by)
			VALUES (?, ?, ?, ?, 'active', now() - interval '10 minutes', ?)`, gExp, u2, n1, sub2, admUID)
		s.exec(`INSERT INTO node_grants (id, user_id, node_id, subscription_id, status, expires_at, traffic_limit, traffic_used, traffic_period_end, traffic_anchor, created_by)
			VALUES (?, ?, ?, ?, 'active', now() + interval '10 days', 100000, 12345, now() - interval '5 minutes', now() - interval '35 days', ?)`, gRoll, u2, n2, sub2, admUID)

		var expCount, rollCount, grantExpCount, grantRollCount atomic.Int64
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				stE, err := s.svc.sub.ExpireDue(context.Background())
				if err != nil {
					t.Errorf("sub.ExpireDue: %v", err)
				}
				expCount.Add(int64(stE.Expired))

				stR, err := s.svc.sub.RollQuotas(context.Background())
				if err != nil {
					t.Errorf("sub.RollQuotas: %v", err)
				}
				rollCount.Add(int64(stR.Rolled + stR.Cycle))

				nGE, err := s.svc.sub.ExpireNodeGrants(context.Background())
				if err != nil {
					t.Errorf("ExpireNodeGrants: %v", err)
				}
				grantExpCount.Add(nGE)

				nGR, err := s.svc.sub.RollGrantTraffic(context.Background())
				if err != nil {
					t.Errorf("RollGrantTraffic: %v", err)
				}
				grantRollCount.Add(int64(nGR))
			}()
		}
		close(start)
		wg.Wait()

		if expCount.Load() != 1 {
			t.Fatalf("expected 1 expired sub across 4 workers, got %d", expCount.Load())
		}
		if n := s.count(`SELECT count(*) FROM subscription_events WHERE subscription_id = ? AND event_type = 'expired'`, sub1); n != 1 {
			t.Fatalf("expected 1 expired event for sub1, got %d", n)
		}
		if rollCount.Load() != 1 {
			t.Fatalf("expected 1 quota roll across 4 workers, got %d", rollCount.Load())
		}
		if n := s.count(`SELECT count(*) FROM traffic_reset_logs WHERE subscription_id = ?`, sub2); n != 1 {
			t.Fatalf("expected 1 traffic_reset_logs row for sub2, got %d", n)
		}
		if grantExpCount.Load() != 1 || grantRollCount.Load() != 1 {
			t.Fatalf("expected grantExp=1 grantRoll=1, got %d / %d", grantExpCount.Load(), grantRollCount.Load())
		}
		var usedAfter int64
		s.scan(`SELECT traffic_used FROM node_grants WHERE id = ?`, []any{gRoll}, &usedAfter)
		if usedAfter != 0 {
			t.Fatalf("expected gRoll traffic_used=0, got %d", usedAfter)
		}
	})

	// ---- 2) DualWorker Payment ReconcileDue（查单巡检防重查重入账） ----
	t.Run("DualWorkerPaymentPatrol", func(t *testing.T) {
		var queryHits atomic.Int64
		patrolGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api.php" && r.URL.Query().Get("act") == "order" {
				queryHits.Add(1)
				time.Sleep(40 * time.Millisecond)
				outNo := r.URL.Query().Get("out_trade_no")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":         1,
					"status":       1,
					"trade_no":     "PATROL-TR-" + outNo,
					"out_trade_no": outNo,
					"money":        "10.00",
					"type":         "alipay",
				})
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(patrolGW.Close)

		pCode := s.epayProvider(patrolGW.URL)
		_, uTok := s.user()
		ordID, _ := s.buyAndPay(uTok, planID, priceID, pCode)
		// 满足 FirstDelay（默认 1 分钟后开始巡检）
		s.exec(`UPDATE payment_intents SET created_at = now() - interval '5 minutes' WHERE order_id = ?`, ordID)

		var queried, reconciled atomic.Int64
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				st, err := s.svc.payment.ReconcileDue(context.Background())
				if err != nil {
					t.Errorf("ReconcileDue err: %v", err)
				}
				queried.Add(int64(st.Queried))
				reconciled.Add(int64(st.Reconciled))
			}()
		}
		close(start)
		wg.Wait()

		if queryHits.Load() != 1 || queried.Load() != 1 || reconciled.Load() != 1 {
			t.Fatalf("payment patrol concurrency mismatch: hits=%d queried=%d reconciled=%d (want 1,1,1)",
				queryHits.Load(), queried.Load(), reconciled.Load())
		}
		s.assertLedgerBalanced()
	})

	// ---- 3) DualWorker Reseller SweepExpiredAccounts（并发清理过期分销账号） ----
	t.Run("DualWorkerResellerSweepExpiredAccounts", func(t *testing.T) {
		if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/settings/reseller",
			`{"enabled":true,"discount_bp":8000,"daily_limit":50}`); st != http.StatusOK {
			t.Fatalf("enable reseller: %d %s", st, b)
		}
		resUID, resTok := s.user()
		if st, b := s.api(s.adm, admTok, http.MethodPost, fmt.Sprintf("/v1/users/%s/balance", resUID),
			`{"amount":5000,"reason":"分销开卡余额"}`); st != http.StatusOK && st != http.StatusCreated {
			t.Fatalf("fund reseller: %d %s", st, b)
		}
		if st, b := s.api(s.pub, resTok, http.MethodPost, "/v1/me/reseller/apply",
			`{"contact":"@wktest","channel":"tg","expected_volume":"10"}`); st != http.StatusCreated && st != http.StatusOK {
			t.Fatalf("apply reseller: %d %s", st, b)
		}
		stApps, bApps := s.api(s.adm, admTok, http.MethodGet, "/v1/reseller/applications?status=pending", "")
		if stApps != http.StatusOK {
			t.Fatalf("list reseller apps: %d %s", stApps, bApps)
		}
		apps := decode[struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}](t, bApps)
		for _, ap := range apps.Items {
			if st, b := s.api(s.adm, admTok, http.MethodPost, "/v1/reseller/applications/"+ap.ID+"/approve", `{}`); st != http.StatusOK && st != http.StatusNoContent {
				t.Fatalf("approve reseller: %d %s", st, b)
			}
		}
		if st, b := s.api(s.adm, admTok, http.MethodPut, "/v1/subscription-domains",
			`{"groups":[{"name":"默认","is_default":true,"domains":[{"base_url":"https://sub.example.test","weight":100}],"user_group_ids":[]},{"name":"分销","is_reseller":true,"domains":[{"base_url":"https://rsub.example.test","weight":100}],"user_group_ids":[]}]}`); st != http.StatusOK {
			t.Fatalf("set reseller domains: %d %s", st, b)
		}
		stOpen, bOpen := s.api(s.pub, resTok, http.MethodPost, "/v1/me/reseller/open", fmt.Sprintf(
			`{"plan_id":"%s","price_id":"%s","count":1,"labels":["wk客户"]}`, planID, priceID))
		if stOpen != http.StatusCreated && stOpen != http.StatusOK {
			t.Fatalf("reseller open: %d %s", stOpen, bOpen)
		}
		if st, b := s.api(s.pub, resTok, http.MethodPost, "/v1/me/reseller/accounts", `{}`); st != http.StatusOK {
			t.Fatalf("reseller accounts: %d %s", st, b)
		}
		var rSubID, accUID uuid.UUID
		s.scan(`SELECT id, account_user_id FROM subscriptions WHERE user_id = ? AND reseller = true`, []any{resUID}, &rSubID, &accUID)
		if accUID == uuid.Nil {
			t.Fatal("expected reseller open to create linked account_user_id")
		}
		// 设为已激活且到期 35 天（超过 30 天宽限期）
		s.exec(`UPDATE subscriptions SET activation_pending = false, status = 'expired', current_period_start = now() - interval '65 days', current_period_end = now() - interval '35 days' WHERE id = ?`, rSubID)

		var purgedSum, failedSum atomic.Int64
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				rep, err := s.svc.reseller.SweepExpiredAccounts(context.Background(), false)
				if err != nil {
					t.Errorf("SweepExpiredAccounts err: %v", err)
				}
				purgedSum.Add(int64(rep.Purged))
				failedSum.Add(int64(rep.Failed))
			}()
		}
		close(start)
		wg.Wait()

		t.Logf("reseller sweep concurrency result: purged=%d failed=%d", purgedSum.Load(), failedSum.Load())
		if purgedSum.Load() != 1 {
			t.Fatalf("expected total purged=1, got %d (failed=%d)", purgedSum.Load(), failedSum.Load())
		}
		if failedSum.Load() != 0 {
			t.Fatalf("concurrent SweepExpiredAccounts produced spurious failures: failed=%d", failedSum.Load())
		}
		if n := s.count(`SELECT count(*) FROM audit_events WHERE action = 'reseller.account_expired' AND resource_id = ?`, accUID); n != 1 {
			t.Fatalf("expected 1 reseller.account_expired audit, got %d", n)
		}
	})

	// ---- 4) DualWorker Notify Publish + Scan + Webhook Dispatch ----
	t.Run("DualWorkerNotifyPublishScanAndWebhookDispatch", func(t *testing.T) {
		// 定时公告：先按未来时刻建 scheduled，再拨回过去触发 PublishDueAnnouncements
		future := time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339)
		stAnn, bAnn := s.api(s.adm, admTok, http.MethodPost, "/v1/announcements", fmt.Sprintf(
			`{"title":"定时公告并发测试","body":"正文","severity":"notice","publish_at":"%s","publish":true}`, future))
		if stAnn != http.StatusCreated && stAnn != http.StatusOK {
			t.Fatalf("create scheduled announcement: %d %s", stAnn, bAnn)
		}
		annID := decode[struct {
			ID uuid.UUID `json:"id"`
		}](t, bAnn).ID
		s.exec(`UPDATE announcements SET publish_at = now() - interval '2 minutes' WHERE id = ?`, annID)

		// 注册一个指向本机 httptest 的 plugin hook 并注入 1 条待投递记录
		var hookHits atomic.Int64
		hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hookHits.Add(1)
			time.Sleep(30 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(hookSrv.Close)

		stHook, bHook := s.api(s.adm, admTok, http.MethodPost, "/v1/plugin-hooks", fmt.Sprintf(
			`{"code":"wk-hook","name":"测试钩子","enabled":true,"events":["order.paid"],"endpoint_url":"%s","timeout_ms":3000,"max_attempts":3}`, hookSrv.URL))
		if stHook != http.StatusCreated && stHook != http.StatusOK {
			t.Fatalf("save hook: %d %s", stHook, bHook)
		}
		var hookID uuid.UUID
		s.scan(`SELECT id FROM plugin_hooks WHERE code = 'wk-hook'`, nil, &hookID)
		s.exec(`INSERT INTO plugin_hook_deliveries (id, hook_id, event, dedupe_key, payload, status, attempts, max_attempts, next_retry_at)
			VALUES (?, ?, 'order.paid', 'wk-dedupe-1', '{"ok":true}'::jsonb, 'queued', 0, 3, now() - interval '1 second')`,
			uuid.Must(uuid.NewV7()), hookID)

		var pubSum, scanSum, hookDispatchSum atomic.Int64
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				p, err := s.svc.notify.PublishDueAnnouncements(context.Background())
				if err != nil {
					t.Errorf("PublishDueAnnouncements: %v", err)
				}
				pubSum.Add(int64(p))

				n, err := s.svc.notify.Scan(context.Background())
				if err != nil {
					t.Errorf("notify.Scan: %v", err)
				}
				scanSum.Add(int64(n))

				d, err := s.svc.webhook.Dispatch(context.Background())
				if err != nil {
					t.Errorf("webhook.Dispatch: %v", err)
				}
				hookDispatchSum.Add(int64(d))
			}()
		}
		close(start)
		wg.Wait()

		if pubSum.Load() != 1 {
			t.Fatalf("expected announcement published exactly once across 4 workers, got %d", pubSum.Load())
		}
		if hookHits.Load() != 1 || hookDispatchSum.Load() != 1 {
			t.Fatalf("expected 1 webhook HTTP hit & 1 dispatched across 4 workers, got hits=%d dispatched=%d",
				hookHits.Load(), hookDispatchSum.Load())
		}
		// 通知事件表去重键唯一，不应有任何重复
		if n := s.count(`SELECT count(*) FROM (SELECT dedupe_key FROM notification_events GROUP BY dedupe_key HAVING count(*) > 1) d`); n != 0 {
			t.Fatalf("found duplicate notification_events dedupe_keys: %d", n)
		}
		t.Logf("notify scan total newly written across 4 concurrent workers: %d", scanSum.Load())
	})

	// ---- 5) jobs.PurgeInBatches 取消截断 & notify_scan_cursors 游标单调性 ----
	t.Run("JobsPurgeCancelAndNotifyCursorMonotonicity", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		total, err := jobs.PurgeInBatches(ctx, 10, 10, func(_ context.Context, limit int) (int64, error) {
			calls++
			if calls == 2 {
				cancel()
			}
			return int64(limit), nil
		})
		if !errors.Is(err, context.Canceled) || total != 20 || calls != 2 {
			t.Fatalf("PurgeInBatches cancel: total=%d calls=%d err=%v (want 20, 2, context.Canceled)", total, calls, err)
		}

		// 验证慢 Worker 晚写回旧游标不会把 notify_scan_cursors 倒退
		nr := notifyrepo.New(s.db)
		s.exec(`DELETE FROM notify_scan_cursors WHERE name = 'order_paid'`)
		t1 := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Microsecond)
		t2 := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Microsecond)
		id1 := uuid.Must(uuid.NewV7())
		id2 := uuid.Must(uuid.NewV7())
		if err := nr.SetScanCursor(context.Background(), "order_paid", notifyrepo.ScanCursor{At: t2, ID: id2}); err != nil {
			t.Fatal(err)
		}
		if err := nr.SetScanCursor(context.Background(), "order_paid", notifyrepo.ScanCursor{At: t1, ID: id1}); err != nil {
			t.Fatal(err)
		}
		got, ok, err := nr.ScanCursor(context.Background(), "order_paid")
		if err != nil || !ok {
			t.Fatalf("ScanCursor: ok=%v err=%v", ok, err)
		}
		if got.At.Before(t2) || got.ID != id2 {
			t.Fatalf("notify_scan_cursors regressed backward from (%v,%s) to (%v,%s)", t2, id2, got.At, got.ID)
		}
	})

	s.assertIntegrityClean()
}
