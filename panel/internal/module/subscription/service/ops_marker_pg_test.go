package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 运维拉取（带对了运维令牌，00130）：日志照记并标 ops，凭据的「最近拉取」不动；
// 溯源、防御读、画像的来源数都不算它，后台访问明细与画像的拉取列表能看到并带标记。
func TestOpsFetchMarkedAndExcludedPG(t *testing.T) {
	de := newDeliveryEnv(t, false)
	ctx := de.txCtx()
	user := newUser(t, de.env, ctx)
	planID, versionID := newPlan(t, de.env, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})
	sub := provision(t, de.env, ctx, user, planID, versionID, "ops")
	var cred uuid.UUID
	if err := de.row(ctx, `SELECT id FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, sub.ID).Scan(&cred); err != nil {
		t.Fatalf("读凭据: %v", err)
	}
	opsIP, userIP := traceIPv6(t), traceIPv6(t)
	d := de.svc.delivery
	opsID := uuid.NewString()
	opsCtx := reqmeta.With(ctx, reqmeta.Meta{IP: opsIP, UserAgent: "clash.meta", Ops: true, RequestID: opsID})
	for i := 0; i < 3; i++ {
		if err := de.svc.recordFetch(opsCtx, d, fetchEntry{credID: &cred, subID: &sub.ID, result: FetchOK, family: "clash"}); err != nil {
			t.Fatalf("运维拉取记日志: %v", err)
		}
	}
	if err := de.svc.recordFetch(pullCtx(ctx, userIP, "clash.meta"), d, fetchEntry{credID: &cred, subID: &sub.ID, result: FetchOK, family: "clash"}); err != nil {
		t.Fatalf("用户拉取记日志: %v", err)
	}

	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_fetch_log WHERE subscription_id = ? AND ops`, sub.ID); n != 3 {
		t.Fatalf("运维拉取应记 3 行并标 ops，得到 %d", n)
	}
	var fetchCount int64
	if err := de.row(ctx, `SELECT fetch_count FROM subscription_credentials WHERE id = ?`, cred).Scan(&fetchCount); err != nil {
		t.Fatal(err)
	}
	if fetchCount != 1 {
		t.Fatalf("凭据拉取次数只算用户那 1 次，得到 %d", fetchCount)
	}

	since := time.Now().Add(-time.Hour)
	ips, err := de.svc.TraceFetchIPs(ctx, identitysvc.TraceFetchIPQuery{Since: since, ExtraIPs: []string{opsIP, userIP}})
	if err != nil {
		t.Fatalf("溯源按 IP: %v", err)
	}
	seen := map[string]int{}
	for _, r := range ips.Rows {
		seen[r.IP] = r.Fetches
	}
	if _, ok := seen[opsIP]; ok {
		t.Fatalf("溯源不该有运维来源：%v", seen)
	}
	if seen[userIP] != 1 {
		t.Fatalf("用户来源应有 1 次：%v", seen)
	}
	if rows, err := de.svc.FetchByIP(ctx, opsIP, since, 10); err != nil || len(rows) != 0 {
		t.Fatalf("防御按来源读不该有运维拉取：%d 行，%v", len(rows), err)
	}
	if rows, err := de.svc.FetchByUser(ctx, user, since, 10); err != nil || len(rows) != 1 {
		t.Fatalf("防御按用户读只该有用户那 1 行：%d 行，%v", len(rows), err)
	}

	recs, sources, err := de.svc.UserFetches(ctx, user)
	if err != nil {
		t.Fatalf("画像拉取: %v", err)
	}
	if sources != 1 {
		t.Fatalf("近 7 天来源数只算用户的 1 个，得到 %d", sources)
	}
	ops := 0
	for _, r := range recs {
		if r.Ops {
			ops++
			if r.IP != opsIP || r.RequestID == nil || *r.RequestID != opsID {
				t.Fatalf("运维行的来源或请求编号不对：%+v", r)
			}
		} else if r.RequestID != nil {
			t.Fatalf("未带编号的拉取不应补造编号：%+v", r)
		}
	}
	if len(recs) != 4 || ops != 3 {
		t.Fatalf("画像拉取列表应列全部 4 行、其中 3 行带运维标记：%d 行、%d 行运维", len(recs), ops)
	}
}
