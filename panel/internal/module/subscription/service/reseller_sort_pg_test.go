package service

// 分销中心列表的排序与快捷筛选：3 天内到期、还没账号、疑似分享（近 7 天成功、非运维拉取的不同来源超过 5 个），
// 排序按快到期（待激活排最后）、按本期用量；非法排序 422。

import (
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/repo"
)

func TestResellerQuickFiltersAndSort(t *testing.T) {
	de := newDeliveryEnv(t, true)
	ctx := de.txCtx()
	owner := newUser(t, de.env, ctx)
	planID, versionID := newPlan(t, de.env, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	open := func(label string) Subscription {
		t.Helper()
		sub, err := de.svc.Provision(ctx, Provision{
			UserID: owner, PlanID: planID, PlanVersionID: versionID, Price: monthly(), Label: label,
			Actor: Actor{Kind: ActorSystem}, Reseller: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	a, b, c := open("快到期"), open("用得多"), open("还没用")
	// a 两天后到期、b 十天后到期、c 仍待激活；本期流量 a 1G、b 5G
	for _, x := range []struct {
		id   uuid.UUID
		days int
		used int64
	}{{a.ID, 2, gib}, {b.ID, 10, 5 * gib}} {
		de.exec(t, ctx, `UPDATE subscriptions SET activation_pending = false, status = 'active',
			current_period_start = now() - interval '1 day', current_period_end = now() + make_interval(days => ?) WHERE id = ?`, x.days, x.id)
		de.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '1 day', period_end = now() + make_interval(days => ?), consumed = ?
			WHERE subscription_id = ? AND metric = ?`, x.days, x.used, x.id, MetricTraffic)
	}
	ids := func(f ResellerFilter) []uuid.UUID {
		t.Helper()
		page, err := de.svc.ResellerSubscriptions(ctx, owner, f)
		if err != nil {
			t.Fatal(err)
		}
		if f.Limit == 0 && page.Total != len(page.Items) {
			t.Fatalf("总数 %d 与本页 %d 不符", page.Total, len(page.Items))
		}
		out := make([]uuid.UUID, len(page.Items))
		for i, it := range page.Items {
			out[i] = it.ID
		}
		return out
	}
	same := func(name string, got []uuid.UUID, want ...uuid.UUID) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v want %v", name, got, want)
			}
		}
	}

	same("默认新开的在前", ids(ResellerFilter{}), c.ID, b.ID, a.ID)
	same("快到期在前、待激活最后", ids(ResellerFilter{Sort: "expire"}), a.ID, b.ID, c.ID)
	same("用量多的在前", ids(ResellerFilter{Sort: "traffic"}), b.ID, a.ID, c.ID)
	same("用量排序翻页", ids(ResellerFilter{Sort: "traffic", Limit: 1, Offset: 1}), a.ID)
	same("3 天内到期", ids(ResellerFilter{Expiry: "3"}), a.ID)
	same("3 天内到期叠加用量排序", ids(ResellerFilter{Expiry: "7", Sort: "traffic"}), a.ID)

	acc := newUser(t, de.env, ctx)
	de.exec(t, ctx, `UPDATE subscriptions SET account_user_id = ? WHERE id = ?`, acc, a.ID)
	same("还没账号", ids(ResellerFilter{NoAccount: true}), c.ID, b.ID)

	// b：近 7 天 6 个不同来源（成功）；a：6 个来源但都在 8 天前；c：6 个来源但是运维拉取或失败
	fetch := func(sub uuid.UUID, n int, ago string, result string, ops bool) {
		t.Helper()
		de.exec(t, ctx, `INSERT INTO subscription_fetch_log (credential_id, subscription_id, ua_family, result, ops, ip_hash, fetched_at)
			SELECT sc.id, sc.subscription_id, 'clash', ?, ?, sha256(convert_to(sc.id::text || g::text, 'UTF8')), now() - ?::interval
			  FROM subscription_credentials sc, generate_series(1, ?) g
			 WHERE sc.subscription_id = ? AND sc.status = 'active'`, result, ops, ago, n, sub)
	}
	fetch(b.ID, repo.ResellerSharedSources+1, "1 hour", "ok", false)
	fetch(a.ID, repo.ResellerSharedSources+1, "8 days", "ok", false)
	fetch(c.ID, repo.ResellerSharedSources+1, "1 hour", "ok", true)
	fetch(c.ID, repo.ResellerSharedSources+1, "1 hour", "expired", false)
	same("疑似分享", ids(ResellerFilter{Shared: true}), b.ID)
	fetch(a.ID, repo.ResellerSharedSources, "1 hour", "ok", false)
	same("刚好 5 个来源不算", ids(ResellerFilter{Shared: true}), b.ID)

	if _, err := de.svc.ResellerSubscriptions(ctx, owner, ResellerFilter{Sort: "bogus"}); err == nil {
		t.Fatal("非法排序应 422")
	}
}
