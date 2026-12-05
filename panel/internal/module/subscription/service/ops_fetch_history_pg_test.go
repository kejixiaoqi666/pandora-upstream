package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// 用户详情「订阅记录」的真 SQL（repo.OpsUserFetchPage）：只列本人各条链接的拉取、新的在前；
// 线路数只有成功的有、字节数成功与过期提示有，其余为空；翻页、越界、[from, to) 两端。
func TestUserFetchHistoryPG(t *testing.T) {
	de := newDeliveryEnv(t, false)
	ctx := de.txCtx()
	user, other := newUser(t, de.env, ctx), newUser(t, de.env, ctx)
	planID, versionID := newPlan(t, de.env, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})
	subA := provision(t, de.env, ctx, user, planID, versionID, "fh-a")
	subB := provision(t, de.env, ctx, user, planID, versionID, "fh-b")
	subO := provision(t, de.env, ctx, other, planID, versionID, "fh-o")
	cred := func(subID uuid.UUID) (uuid.UUID, string) {
		var id uuid.UUID
		var prefix string
		if err := de.row(ctx, `SELECT id, token_prefix FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, subID).Scan(&id, &prefix); err != nil {
			t.Fatalf("读凭据: %v", err)
		}
		return id, prefix
	}
	credA, prefixA := cred(subA.ID)
	credB, prefixB := cred(subB.ID)
	credO, _ := cred(subO.ID)

	d := de.svc.delivery
	// 同一事务里 now() 不变，按插入顺序 id 递增：倒序就是后插的在前
	for _, f := range []struct {
		cred   uuid.UUID
		sub    uuid.UUID
		ip, ua string
		e      fetchEntry
	}{
		{credA, subA.ID, "203.0.113.7", "clash-verge/v2", fetchEntry{result: FetchOK, family: "clash", format: "clash", nodeCount: 12, bytesSent: 3000}},
		{credA, subA.ID, "203.0.113.8", "sing-box", fetchEntry{result: FetchRateLimited, family: "singbox"}},
		{credB, subB.ID, "198.51.100.4", "Shadowrocket", fetchEntry{result: FetchExpired, family: "shadowrocket", bytesSent: 500}},
		{credO, subO.ID, "192.0.2.1", "other", fetchEntry{result: FetchOK, family: "clash", nodeCount: 3, bytesSent: 100}},
	} {
		e := f.e
		e.credID, e.subID = &f.cred, &f.sub
		if err := de.svc.recordFetch(pullCtx(ctx, f.ip, f.ua), d, e); err != nil {
			t.Fatalf("记拉取: %v", err)
		}
	}

	now := time.Now().UTC()
	recs, total, err := de.svc.UserFetchHistory(ctx, user, now.Add(-time.Hour), now.Add(time.Hour), 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(recs) != 3 {
		t.Fatalf("应只列本人的 3 次拉取：total=%d len=%d", total, len(recs))
	}
	exp, rl, ok := recs[0], recs[1], recs[2]
	if ok.Result != FetchOK || ok.IP != "203.0.113.7" || ok.UserAgent != "clash-verge/v2" || ok.Format != "clash" || ok.TokenPrefix != prefixA ||
		ok.NodeCount == nil || *ok.NodeCount != 12 || ok.Bytes == nil || *ok.Bytes != 3000 {
		t.Fatalf("成功的拉取不对：%+v", ok)
	}
	if rl.Result != FetchRateLimited || rl.NodeCount != nil || rl.Bytes != nil || rl.TokenPrefix != prefixA {
		t.Fatalf("被限流的拉取不该有线路数与字节数：%+v", rl)
	}
	if exp.Result != FetchExpired || exp.NodeCount != nil || exp.Bytes == nil || *exp.Bytes != 500 || exp.TokenPrefix != prefixB {
		t.Fatalf("过期提示只有字节数、链接前缀是另一条：%+v", exp)
	}

	page, total, err := de.svc.UserFetchHistory(ctx, user, now.Add(-time.Hour), now.Add(time.Hour), 1, 1)
	if err != nil || total != 3 || len(page) != 1 || page[0].Result != FetchRateLimited {
		t.Fatalf("第二页应是被限流那次：total=%d %+v %v", total, page, err)
	}
	page, total, err = de.svc.UserFetchHistory(ctx, user, now.Add(-time.Hour), now.Add(time.Hour), 1, 5)
	if err != nil || total != 3 || len(page) != 0 {
		t.Fatalf("越界的页应为空但带总数：total=%d len=%d %v", total, len(page), err)
	}

	day := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{day.Add(-time.Microsecond), day, day.AddDate(0, 0, 1)} {
		de.exec(t, ctx, `INSERT INTO subscription_fetch_log (credential_id, subscription_id, ua_family, result, fetched_at) VALUES (?, ?, 'edge', 'ok', ?)`, credA, subA.ID, at)
	}
	page, total, err = de.svc.UserFetchHistory(ctx, user, day, day.AddDate(0, 0, 1), 50, 0)
	if err != nil || total != 1 || len(page) != 1 || !page[0].At.Equal(day) {
		t.Fatalf("[from, to) 应只含起点那一条：total=%d %+v %v", total, page, err)
	}
}
