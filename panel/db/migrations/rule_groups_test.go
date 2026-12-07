package migrations

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// 00190：不是新装的库（users 或 subscriptions 有行）种「两组预置开着」，再经之后补预置规则的迁移（00219）补齐，
// 内容与 settings 的缺省（除开关外）逐项相同；新装库不写行（代码缺省两组关着）。不只 Xboard 迁入站：升级前每个站的订阅都写死带这两组。
// 每个子用例在回滚事务里先 Down 再摆数据再 Up。以后再改预置缺省，照 00219 加一个补规则的迁移并接进 ruleGroupPatches。
func TestRuleGroupsSeededOnExistingSites(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	source, err := files.ReadFile("00190_subscription_rule_groups.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	up += ruleGroupPatches(t)
	wantSeed := settingssvc.DefaultSubscriptionRuleGroups()
	for i := range wantSeed {
		wantSeed[i].Enabled = true
	}

	for _, tc := range []struct {
		name string
		seed string // 拿到一个刚建的用户 id
		want bool   // 是否种行
	}{
		{name: "新装：不写行"},
		{name: "已在跑、不是 Xboard 迁入、只有用户：种成开着", seed: `SELECT $1::uuid`, want: true},
		{
			name: "有迁入的旧订单：种成开着",
			seed: `INSERT INTO legacy_orders (source, source_order_id, trade_no, user_id, kind, status, period, total_amount, created_at, paid_at)
			       VALUES ('xboard', 1, 'mig-rule-groups-1', $1, 'new', 'completed', 'monthly', 10, now() - interval '90 days', now() - interval '90 days')`,
			want: true,
		},
		{
			name: "有迁入账号的旧口令哈希：种成开着",
			seed: `INSERT INTO user_legacy_passwords (user_id, algo, hash) VALUES ($1, 'bcrypt', '$2a$10$' || repeat('a', 53))`,
			want: true,
		},
		{
			name: "只有迁入的期初佣金：种成开着",
			seed: `WITH k AS (SELECT gen_random_uuid() AS id),
			       t AS (INSERT INTO ledger_transactions (kind, source_type, source_id, actor_kind)
			             SELECT 'commission_opening', 'commission_opening', k.id, 'system' FROM k RETURNING id, source_id)
			       INSERT INTO commission_openings (id, user_id, amount, source, ledger_txn_id) SELECT t.source_id, $1, 10, 'xboard', t.id FROM t`,
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transaction, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = transaction.Rollback() }()
			if _, err := transaction.ExecContext(ctx, down); err != nil {
				t.Fatalf("down: %v", err)
			}
			for _, table := range []string{"legacy_orders", "user_legacy_passwords"} {
				if _, err := transaction.ExecContext(ctx, "DELETE FROM "+table); err != nil {
					t.Fatalf("清 %s: %v", table, err)
				}
			}
			var users, subs int
			if err := transaction.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM subscriptions)`).Scan(&users, &subs); err != nil || users != 0 || subs != 0 {
				t.Fatalf("维护库的 users、subscriptions 应为空：%d、%d 行，%v", users, subs, err)
			}
			if tc.seed != "" {
				var userID string
				if err := transaction.QueryRowContext(ctx, `INSERT INTO users (email) VALUES ('mig-rule-groups@example.test') RETURNING id`).Scan(&userID); err != nil {
					t.Fatal(err)
				}
				if _, err := transaction.ExecContext(ctx, tc.seed, userID); err != nil {
					t.Fatalf("seed: %v", err)
				}
			}
			if _, err := transaction.ExecContext(ctx, up); err != nil {
				t.Fatalf("up: %v", err)
			}
			// 补规则的迁移重跑一遍不重复追加
			if _, err := transaction.ExecContext(ctx, ruleGroupPatches(t)); err != nil {
				t.Fatalf("重跑补规则: %v", err)
			}
			var raw []byte
			err = transaction.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'subscription.rule_groups'`).Scan(&raw)
			if !tc.want {
				if err == nil {
					t.Fatalf("新装库不该有这一行：%s", raw)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []settingssvc.SubscriptionRuleGroup
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, wantSeed) {
				t.Fatalf("种的值与 settings 缺省（开着）不同：\n%+v\n%+v", got, wantSeed)
			}
		})
	}
}

// ruleGroupPatches 是 00190 之后给已存分流组补预置规则的迁移的 Up 正文，按号连起来。
func ruleGroupPatches(t *testing.T) string {
	t.Helper()
	var out string
	for _, name := range []string{"00219_rule_groups_claude_googleapis.sql"} {
		source, err := files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		up, _, ok := strings.Cut(string(source), "-- +goose Down")
		if !ok {
			t.Fatalf("%s 没有 Down", name)
		}
		out += "\n" + up
	}
	return out
}

// 00219 只给 preset = claude 的组补 DOMAIN,claude.googleapis.com：管理员改过的组追加到末尾，已有不重复，
// 到 500 条上限不加，别的组（含名字里带 Claude 的自建组）不动。
func TestRuleGroupsClaudeGoogleapisPatch(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	const rule = "DOMAIN,claude.googleapis.com"
	full := make([]string, settingssvc.MaxSubscriptionRuleGroupRules)
	for i := range full {
		full[i] = fmt.Sprintf("DOMAIN,r%d.example.test", i)
	}
	g := func(preset, name string, rules ...string) settingssvc.SubscriptionRuleGroup {
		return settingssvc.SubscriptionRuleGroup{Preset: preset, Name: name, Rules: rules, ExcludeCountries: []string{}}
	}
	for _, tc := range []struct {
		name       string
		stored     []settingssvc.SubscriptionRuleGroup
		wantClaude []string // 补完后 claude 组的规则；自建组一律不变
	}{
		{
			name:       "改过的 Claude 组：追加到末尾",
			stored:     []settingssvc.SubscriptionRuleGroup{g("", "My Claude", "DOMAIN,a.example.test"), g("claude", "AI", "DOMAIN-SUFFIX,claude.ai")},
			wantClaude: []string{"DOMAIN-SUFFIX,claude.ai", rule},
		},
		{
			name:       "管理员已经加过：不重复",
			stored:     []settingssvc.SubscriptionRuleGroup{g("claude", "Claude", rule, "DOMAIN-SUFFIX,claude.ai")},
			wantClaude: []string{rule, "DOMAIN-SUFFIX,claude.ai"},
		},
		{
			name:   "rules 是 null 的坏形状：跳过、不让升级失败",
			stored: []settingssvc.SubscriptionRuleGroup{g("claude", "Claude")},
		},
		{
			name:       "已到上限：不加",
			stored:     []settingssvc.SubscriptionRuleGroup{g("claude", "Claude", full...)},
			wantClaude: full,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transaction, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = transaction.Rollback() }()
			stored, err := json.Marshal(tc.stored)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := transaction.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('subscription.rule_groups', $1::jsonb)
				ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, string(stored)); err != nil {
				t.Fatal(err)
			}
			if _, err := transaction.ExecContext(ctx, ruleGroupPatches(t)); err != nil {
				t.Fatalf("up: %v", err)
			}
			var raw []byte
			if err := transaction.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'subscription.rule_groups'`).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var got []settingssvc.SubscriptionRuleGroup
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			want := slices.Clone(tc.stored)
			for i := range want {
				if want[i].Preset == "claude" {
					want[i].Rules = tc.wantClaude
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("补完的分流组不对：\n%+v\n%+v", got, want)
			}
		})
	}
}
