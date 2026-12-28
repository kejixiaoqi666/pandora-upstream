package migrations

import (
	"context"
	"slices"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/dbbackup"
)

// coreTables 是每天的核心备份带数据的表：除了只带结构的 dbbackup.TelemetryTables，public 下的每张表都要列在这里。
// 新加一张表要决定它归哪边：业务数据、人工维护的配置与结论放这里；能重新上报、重新算出、重新下载的遥测与统计放
// TelemetryTables。两边都没列的表让 TestBackupTelemetryTables 变红，不会悄悄进或不进备份。
var coreTables = []string{
	"access_status", "activity_daily", "admin_alerts", "admin_api_tokens", "admins", "announcements", "audit_events", "audit_names",
	"balance_holds", "bootstrap_tokens", "chain_groups", "chain_members", "commission_entries",
	"commission_forfeitures", "commission_openings", "commission_transfers", "commission_user_overrides",
	"content_pages", "coupon_plans", "coupon_redemptions", "coupons", "entitlements", "feature_switch_accounts", "feature_switches",
	"fleet_rollout", "fleet_rollout_excluded",
	"gift_card_batches", "gift_card_codes", "gift_card_prizes", "gift_card_redemptions", "gift_card_templates",
	"goose_db_version", "guard_canary_bindings", "guard_case_snapshots", "guard_cases", "guard_co_use_disconnects", "guard_gateway_history",
	"guard_insider_account_events", "guard_insiders", "guard_rules", "guard_settings", "guard_sub_verdicts",
	"guard_verdicts", "guard_watch_group_baits", "guard_watch_groups", "guard_watch_member_events", "idempotency_keys", "integrity_checks", "invite_codes", "invite_visit_days", "ip_cluster_reviews",
	"ip_intel_status", "late_payment_cases", "ledger_accounts", "ledger_entries", "ledger_transactions",
	"legacy_orders", "node_ca", "node_cover_hosts", "node_defense_bundle", "node_defense_chain_sources", "node_defense_exemptions",
	"node_defense_group_settings", "node_defense_observation", "node_defense_own_sources",
	"node_defense_policies", "node_defense_rules", "node_defense_settings", "node_defense_signing_key",
	"node_defense_status", "node_ech_keys", "node_grants", "node_outbounds", "node_pool_members",
	"node_pool_user_groups", "node_pools", "node_product_prices", "node_products", "node_relays", "node_routes",
	"node_self_certs", "node_traffic_report_keys", "nodes", "notification_events", "notification_inbox", "notification_preferences",
	"notification_templates", "notify_churn_reasons", "notify_scan_cursors", "order_items", "order_node_periods", "order_reservation_events",
	"order_reservations", "orders", "payment_events", "payment_intents", "payment_providers", "payments",
	"plan_boosts", "plan_node_pools", "plan_versions", "plan_visible_groups", "plans", "plugin_hooks", "prices",
	"purged_identities", "quota_balances", "quota_definitions", "referral_changes", "referrals",
	"registration_sessions", "reseller_account_passwords", "reseller_applications", "reseller_gift_card_batches", "reseller_gift_cards", "reseller_shop_domains", "reseller_storefront_prices", "reseller_storefronts", "resellers", "revenue_report_adjustments",
	"route_group_members", "route_groups", "server_identities", "server_instance_nodes", "server_instance_upgrades", "server_instances",
	"server_upgrades", "servers", "settings", "site_slots", "site_themes", "subscription_credentials",
	"subscription_doh_keys", "subscription_domain_group_user_groups", "subscription_domain_groups",
	"subscription_domains", "subscription_events", "subscription_proxy_graces", "subscription_trials", "subscription_usage_daily",
	"subscriptions", "telegram_bind_codes", "telegram_bindings", "telegram_ticket_messages",
	"ticket_attachment_blobs", "ticket_attachments", "ticket_macros", "ticket_message_revisions",
	"ticket_messages", "tickets", "traffic_reset_logs", "user_device_probes", "user_generation_jobs",
	"user_groups", "user_legacy_passwords", "user_passwords", "user_signup_sources", "user_totp", "user_totp_recovery", "users",
	"verification_codes", "withdrawals",
}

// public 下的每张表恰好归在核心（coreTables）或只备结构（dbbackup.TelemetryTables）其中一边，两边列的表都真实存在
// （改名、删表、新加表没归类都变红）；不在只备结构清单里的表没有外键指向清单里的表：pg_restore 先灌数据再建外键，
// 被指向的表是空的，外键就建不上，整份备份恢复失败。
func TestBackupTelemetryTables(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	if err := Up(ctx, db, 0); err != nil {
		t.Fatalf("up: %v", err)
	}
	tables, err := db.QueryContext(ctx, `SELECT relname FROM pg_class
		WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'p') AND NOT relispartition`)
	if err != nil {
		t.Fatal(err)
	}
	defer tables.Close()
	existing := map[string]bool{}
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err != nil {
			t.Fatal(err)
		}
		existing[name] = true
		core, tele := slices.Contains(coreTables, name), slices.Contains(dbbackup.TelemetryTables, name)
		switch {
		case core && tele:
			t.Errorf("表 %s 同时在核心名单和只备结构清单里，只能归一边", name)
		case !core && !tele:
			t.Errorf("表 %s 没归类：业务数据加进本文件的 coreTables，遥测与统计加进 dbbackup.TelemetryTables", name)
		}
	}
	if err := tables.Err(); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Concat(coreTables, dbbackup.TelemetryTables) {
		if !existing[name] {
			t.Errorf("名单里的表 %s 不存在（改名或删表后要同步名单）", name)
		}
	}
	// public 之外只许有迁移账表：backup-postgres.sh 整库导出（只排除 public 下遥测表的数据），账表随核心备份走，
	// 恢复后 pandora migrate verify 照样对得上；别的 schema 冒出新表就要先想清楚它进不进备份
	others, err := db.QueryContext(ctx, `SELECT n.nspname || '.' || c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
		  AND n.nspname NOT IN ('public', 'pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%'
		  AND n.nspname NOT LIKE 'ledger_t_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer others.Close()
	var outside []string
	for others.Next() {
		var name string
		if err := others.Scan(&name); err != nil {
			t.Fatal(err)
		}
		outside = append(outside, name)
	}
	if err := others.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(outside, []string{ledgerSchema + ".ledger"}) {
		t.Errorf("public 之外的表 = %v，只应有迁移账表 %s.ledger", outside, ledgerSchema)
	}
	rows, err := db.QueryContext(ctx, `SELECT conrelid::regclass::text, confrelid::regclass::text FROM pg_constraint
		WHERE contype = 'f' AND connamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(dbbackup.TelemetryTables, to) && !slices.Contains(dbbackup.TelemetryTables, from) {
			t.Errorf("%s 有外键指向只备结构的 %s：恢复核心备份时这条外键建不上", from, to)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
