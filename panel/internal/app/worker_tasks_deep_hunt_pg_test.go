package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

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
	s.exec(`INSERT INTO node_pools (id, code, name) VALUES (?, ?, '测试池')`, poolID, "wk-pool-"+randHex(12))
	s.exec(`INSERT INTO servers (id, name, hostname, status, last_heartbeat_at) VALUES (?, ?, 'wk-live.test', 'ready', now())`,
		srvID, "wk-live-srv-"+randHex(12))
	s.exec(`INSERT INTO nodes (id, name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4, protocol_schema_version, protocol_config)
		VALUES (?, ?, '在线节点', ?, 'active', 'vless', 'wk-live.test', 24099, 'tcp', 1, '{}'::jsonb)`,
		nodeID, "wk-live-node-"+randHex(12), srvID)
	s.exec(`INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?)`, nodeID, poolID)
	s.exec(`INSERT INTO plan_node_pools (plan_id, pool_id) VALUES (?, ?)`, planID, poolID)
	return planID, priceID
}

// TestWorkerTasksDeepHuntSubscriptionResellerNotifyWebhook 是 PR #196 引入修复的配套回归：
// 1. 分销到期清理 reseller.SweepExpiredAccounts 双 Worker 并发重入不误报错、不双记审计（ad74aadc4）；
// 2. notify_scan_cursors 游标只进不退（d232bf8ac）。
func TestWorkerTasksDeepHuntSubscriptionResellerNotifyWebhook(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, deepHuntWorkerTables...)

	_, admTok := s.admin()
	planID, priceID := s.planWithServingNode(1000)

	// ---- DualWorker Reseller SweepExpiredAccounts（并发清理过期分销账号） ----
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

	// ---- jobs.PurgeInBatches 取消截断 & notify_scan_cursors 游标单调性 ----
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

var deepHuntMoneyTables = append(append([]string(nil), moneyPathTables...),
	"coupons", "coupon_redemptions",
	"gift_card_redemptions", "gift_card_codes", "gift_card_batches", "gift_card_templates",
	"withdrawals", "commission_transfers", "commission_forfeitures", "idempotency_keys",
)

var deepHuntIDORTables = append(append([]string(nil), deepHuntMoneyTables...),
	"tickets", "ticket_messages", "ticket_attachments",
	"node_grants", "nodes", "servers", "node_products",
	"reseller_applications", "resellers",
	"plans", "plan_versions", "prices",
)
