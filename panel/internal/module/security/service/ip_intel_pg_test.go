package service

// 后台「IP 情报」页（ip_intel.go + repo/ip_intel.go）的 PostgreSQL 集成测试：造规则与小时汇总，核对汇总、档案表、过滤与归属来源。
// 同包别的用例可能提交过规则，所以断言只看本用例造的前缀，计数类断言用前后差值。

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// fakeOwnerSrc 按地址给归属单位与来源标记。
type fakeOwnerSrc map[string][2]string

func (f fakeOwnerSrc) Lookup(a netip.Addr) string { return f[a.String()][0] }
func (f fakeOwnerSrc) LookupWithSource(a netip.Addr) (string, string) {
	v := f[a.String()]
	return v[0], v[1]
}

func ipIntelRule(t *testing.T, e *trafficEnv, ctx context.Context, prefix, origin, status, evidence string, strikes int, ttl int, createdAgo, activatedAgo, revokedAgo time.Duration, now time.Time) {
	t.Helper()
	created := now.Add(-createdAgo)
	var activated, revoked any
	if activatedAgo > 0 {
		activated = now.Add(-activatedAgo)
	}
	if revokedAgo > 0 {
		revoked = now.Add(-revokedAgo)
	}
	expires := created.Add(7 * 24 * time.Hour)
	if activatedAgo > 0 {
		expires = now.Add(-activatedAgo).Add(time.Duration(ttl) * time.Second)
	}
	if expires.Before(created.Add(time.Second)) {
		expires = created.Add(time.Second)
	}
	e.mustExec(t, ctx, `INSERT INTO node_defense_rules (prefix, level, reason, origin, status, evidence, strikes, ttl_seconds, created_at, expires_at, activated_at, revoked_at)
		VALUES (?::cidr, 4, 2, ?, ?, ?::jsonb, ?, ?, ?, ?, ?, ?)`,
		prefix, origin, status, evidence, strikes, ttl, created, expires, activated, revoked)
}

func TestIPIntelSummaryAndSourcesPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	now := svc.now()
	svc.UseIPClass(byAddr{
		"198.51.100.11": {Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, ASN: 64500, ASName: "TESTNET-A"},
		"198.51.100.13": {Kind: ipintel.KindScanner, Confidence: ipintel.ConfHigh, ASN: 64501, ASName: "TESTNET-B"},
	})
	svc.UseOwner(fakeOwnerSrc{"198.51.100.11": {"测试单位甲", OwnerFromQQWry}, "198.51.100.13": {"补漏单位乙", OwnerFromFallback}})

	before, err := svc.IPIntelSummary(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}

	scanEv := `[{"code":"score","points":80,"detail":""},{"code":"scanner_fp","points":40,"detail":""}]`
	authEv := `[{"code":"score","points":70,"detail":""},{"code":"auth_attack","points":30,"detail":""}]`
	dcEv := `[{"code":"score","points":60,"detail":""},{"code":"net_domestic_datacenter","points":25,"detail":""}]`
	// P11：先封过一次已到期，现在又被封（重复被封，生效中）。
	ipIntelRule(t, e, ctx, "198.51.100.11/32", "auto", "expired", scanEv, 1, 3600, 5*24*time.Hour, 5*24*time.Hour, 0, now)
	ipIntelRule(t, e, ctx, "198.51.100.11/32", "auto", "active", authEv, 2, 86400, 2*time.Hour, time.Hour, 0, now)
	// P12：待确认的提议（手工来源不带证据）。
	ipIntelRule(t, e, ctx, "198.51.100.12/32", "manual", "pending", `[]`, 1, 3600, time.Hour, 0, 0, now)
	// P13：被撤销，设定 24 小时，实际只封了 1 小时。
	ipIntelRule(t, e, ctx, "198.51.100.13/32", "auto", "revoked", dcEv, 1, 86400, 3*time.Hour, 3*time.Hour, 2*time.Hour, now)

	hr := now.Truncate(time.Hour).Add(-2 * time.Hour)
	e.mustExec(t, ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level) VALUES
		(?, ?, '198.51.100.11', 12, 50, 4), (?, ?, '198.51.100.11', 6, 5, 4), (?, ?, '198.51.100.13', 1, 7, 2)`, hr, srv, hr, srv, hr, srv)

	// 规则丢弃读状态表的累计（节点上报 rule_drops / would_rule_drop），不是小时汇总里的事件等级。
	dr := defReport(e, "boot-intel", 1)
	dr.Stats.RuleDrops, dr.Stats.WouldRuleDrop = 40, 15
	if err := svc.IngestDefense(ctx, srv, dr); err != nil {
		t.Fatal(err)
	}

	// 汇总：关键数按差值，趋势归类按证据码。
	after, err := svc.IPIntelSummary(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if after.Cards.Active-before.Cards.Active != 1 || after.Cards.Pending-before.Cards.Pending != 1 {
		t.Fatalf("生效 / 待确认应各 +1：%+v → %+v", before.Cards, after.Cards)
	}
	if after.Cards.Dropped-before.Cards.Dropped != 40 || after.Cards.WouldDrop-before.Cards.WouldDrop != 15 {
		t.Fatalf("规则丢弃应 +40、本来会丢应 +15（读状态表累计，不看事件等级）：%+v → %+v", before.Cards, after.Cards)
	}
	if len(after.Trend) != 7 {
		t.Fatalf("趋势应逐日补零到 7 天：%d", len(after.Trend))
	}
	bucket := func(bs []IPIntelBucket, k string) int64 {
		for _, b := range bs {
			if b.Key == k {
				return b.N
			}
		}
		return -1
	}
	for _, c := range []struct {
		key  string
		want int64
	}{{IPIntelCatAuth, 1}, {IPIntelCatManual, 1}, {IPIntelCatDatacenter, 1}} {
		if got := bucket(after.Categories, c.key) - bucket(before.Categories, c.key); got != c.want {
			t.Fatalf("原因 %s 应 +%d，实际 %d", c.key, c.want, got)
		}
	}
	// 5 天前那条（扫描器）在 7 天窗口内；时长分档只算生效过的：3600 秒进 1 小时到 1 天档，两条 86400 秒进 1 到 7 天档，待确认的不算。
	if got := bucket(after.Categories, IPIntelCatScan) - bucket(before.Categories, IPIntelCatScan); got != 1 {
		t.Fatalf("scan 应 +1：%d", got)
	}
	for k, want := range map[string]int64{IPIntelDurShort: 0, IPIntelDurHours: 1, IPIntelDurDays: 2, IPIntelDurWeeks: 0} {
		if got := bucket(after.Durations, k) - bucket(before.Durations, k); got != want {
			t.Fatalf("时长档 %s 应 +%d，实际 %d", k, want, got)
		}
	}

	// 档案表。
	v, err := svc.IPIntelSources(ctx, IPIntelFilter{Q: "198.51.100.", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]IPIntelSourceView{}
	for _, s := range v.Sources {
		by[s.Prefix] = s
	}
	p11, p12, p13 := by["198.51.100.11/32"], by["198.51.100.12/32"], by["198.51.100.13/32"]
	if len(v.Sources) != 3 || v.Total != 3 {
		t.Fatalf("应有 3 个来源：%+v", v)
	}
	if p11.Status != IPIntelStatusLive || p11.Bans != 2 || p11.MaxStrikes != 2 || p11.Category != IPIntelCatAuth {
		t.Fatalf("P11：%+v", p11)
	}
	if p11.Owner != "测试单位甲" || p11.OwnerFrom != OwnerFromQQWry || p11.Net.Kind != "datacenter" || p11.Net.ASN != 64500 {
		t.Fatalf("P11 归属：%+v", p11)
	}
	if p11.SetSeconds != 3600+86400 {
		t.Fatalf("P11 设定总时长：%d", p11.SetSeconds)
	}
	if p11.Events != 55 || len(p11.Actions) != 2 || p11.Actions[0].Scenario != DefenseScenarioName(12) || p11.Actions[0].Events != 50 {
		t.Fatalf("P11 做了什么：%+v", p11.Actions)
	}
	if p11.LastSeen == nil || p11.Servers != 1 || len(p11.Daily) != 30 {
		t.Fatalf("P11 最近出现：%+v", p11)
	}
	var daySum int64
	for _, n := range p11.Daily {
		daySum += n
	}
	if daySum != 55 {
		t.Fatalf("P11 每日小柱合计应 55：%d", daySum)
	}
	if p12.Status != IPIntelStatusPending || p12.Category != IPIntelCatManual || p12.Events != 0 {
		t.Fatalf("P12：%+v", p12)
	}
	if p13.Status != IPIntelStatusRevoked || p13.OwnerFrom != OwnerFromFallback || p13.SetSeconds != 86400 || p13.EffSeconds != 3600 || p13.Net.Kind != "scanner" {
		t.Fatalf("P13：%+v", p13)
	}
	if p13.Category != IPIntelCatDatacenter {
		t.Fatalf("P13 原因归类：%s", p13.Category)
	}

	// 页签计数与过滤。
	if v.Counts.All != 3 || v.Counts.Live != 1 || v.Counts.Pending != 1 || v.Counts.Ended != 1 || v.Counts.Repeat != 1 {
		t.Fatalf("页签计数：%+v", v.Counts)
	}
	rep, err := svc.IPIntelSources(ctx, IPIntelFilter{Q: "198.51.100.", Status: "repeat"})
	if err != nil || len(rep.Sources) != 1 || rep.Sources[0].Prefix != "198.51.100.11/32" || rep.Counts.All != 3 {
		t.Fatalf("重复被封：%+v err=%v", rep, err)
	}
	ended, _ := svc.IPIntelSources(ctx, IPIntelFilter{Q: "198.51.100.", Status: "ended"})
	if len(ended.Sources) != 1 || ended.Sources[0].Prefix != "198.51.100.13/32" {
		t.Fatalf("已结束：%+v", ended)
	}
	byOwner, _ := svc.IPIntelSources(ctx, IPIntelFilter{Q: "补漏单位"})
	if len(byOwner.Sources) != 1 || byOwner.Sources[0].Prefix != "198.51.100.13/32" {
		t.Fatalf("按归属单位搜：%+v", byOwner)
	}
	byKind, _ := svc.IPIntelSources(ctx, IPIntelFilter{Q: "198.51.100.", Kind: "scanner"})
	if len(byKind.Sources) != 1 || byKind.Total != 1 {
		t.Fatalf("按网络性质：%+v", byKind)
	}
	page, _ := svc.IPIntelSources(ctx, IPIntelFilter{Q: "198.51.100.", Limit: 1, Offset: 1, Sort: "bans"})
	if len(page.Sources) != 1 || page.Total != 3 {
		t.Fatalf("分页：%+v", page)
	}
	if _, err := svc.IPIntelSources(ctx, IPIntelFilter{Status: "bogus"}); err == nil {
		t.Fatal("非法状态应报错")
	}
	if _, err := svc.IPIntelSummary(ctx, 14); err == nil {
		t.Fatal("非法天数应报错")
	}
}

func TestIPIntelTopPG(t *testing.T) {
	svc, e, ctx, _ := newRulesEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	now := svc.now()
	ev := `[{"code":"score","points":80,"detail":""},{"code":"scanner_fp","points":40,"detail":""}]`
	// 192.0.2.21 在窗口内被封 6 次（最近一次仍生效），192.0.2.22 封 1 次，192.0.2.23 一次没封；
	// 另有一条 40 天前的老规则，不该算进 7 天窗口。
	for i := 0; i < 5; i++ {
		ipIntelRule(t, e, ctx, "192.0.2.21/32", "auto", "expired", ev, 1, 3600, time.Duration(5-i)*24*time.Hour, time.Duration(5-i)*24*time.Hour, 0, now)
	}
	ipIntelRule(t, e, ctx, "192.0.2.21/32", "auto", "active", ev, 2, 86400, 2*time.Hour, time.Hour, 0, now)
	ipIntelRule(t, e, ctx, "192.0.2.21/32", "auto", "expired", ev, 1, 3600, 40*24*time.Hour, 40*24*time.Hour, 0, now)
	ipIntelRule(t, e, ctx, "192.0.2.22/32", "auto", "expired", ev, 1, 3600, 3*24*time.Hour, 3*24*time.Hour, 0, now)

	hr := now.Truncate(time.Hour).Add(-2 * time.Hour)
	e.mustExec(t, ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, max_level) VALUES
		(?, ?, '192.0.2.22', 12, 9000000, 4), (?, ?, '192.0.2.23', 12, 8000000, 2), (?, ?, '192.0.2.21', 12, 100, 4)`, hr, srv, hr, srv, hr, srv)

	v, err := svc.IPIntelTop(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	find := func(list []IPIntelTopEntry, prefix string) (IPIntelTopEntry, int) {
		for i, x := range list {
			if x.Prefix == prefix {
				return x, i
			}
		}
		return IPIntelTopEntry{}, -1
	}
	p21, at21 := find(v.ByBans, "192.0.2.21/32")
	if at21 != 0 || p21.Bans != 6 || !p21.Live || p21.Events != 100 || p21.Throttled != 100 {
		t.Fatalf("被封榜第一应是 .21（窗口内 6 次、正被封）：%d %+v", at21, p21)
	}
	p22, at22 := find(v.ByEvents, "192.0.2.22/32")
	p23, at23 := find(v.ByEvents, "192.0.2.23/32")
	if at22 != 0 || at23 != 1 {
		t.Fatalf("事件榜应是 .22、.23 在前：%d %d", at22, at23)
	}
	if p22.Events != 9000000 || p22.Throttled != 9000000 || p22.Bans != 1 || p22.Live || p22.Servers != 1 || p22.LastSeen == nil {
		t.Fatalf(".22：%+v", p22)
	}
	if p23.Events != 8000000 || p23.Throttled != 8000000 || p23.Bans != 0 {
		t.Fatalf(".23 没被封、事件全是 L2 被限速：%+v", p23)
	}
	if len(v.ByBans) > ipIntelTopLimit || len(v.ByEvents) > ipIntelTopLimit {
		t.Fatalf("每张榜最多 %d 个", ipIntelTopLimit)
	}
	if _, err := svc.IPIntelTop(ctx, 14); err == nil {
		t.Fatal("非法天数应报错")
	}
}

func TestIPIntelCategoryPure(t *testing.T) {
	for _, c := range []struct{ origin, ev, want string }{
		{"manual", `[]`, IPIntelCatManual},
		{"auto", `[{"code":"score","points":90},{"code":"syn_scan","points":50}]`, IPIntelCatScan},
		{"auto", `[{"code":"score","points":90}]`, IPIntelCatOther},
		{"auto", `[{"code":"score","points":90},{"code":"fallback_abuse","points":0},{"code":"cred_rotate","points":20}]`, IPIntelCatAuth},
		{"auto", `not json`, IPIntelCatOther},
		{"auto", `[{"code":"mystery","points":5}]`, IPIntelCatOther},
	} {
		if got := ipIntelCategory(c.origin, c.ev); got != c.want {
			t.Errorf("%s %s → %s，应 %s", c.origin, c.ev, got, c.want)
		}
	}
	for ttl, want := range map[int32]string{59: IPIntelDurShort, 3600: IPIntelDurHours, 86400: IPIntelDurDays, 7 * 86400: IPIntelDurWeeks} {
		if got := ipIntelDurBucket(ttl); got != want {
			t.Errorf("ttl %d → %s，应 %s", ttl, got, want)
		}
	}
}

// 页面把 AS 号写成「AS13335」，照着抄进搜索框要能搜到（问题清单第 15 条）；只写数字、写一半照样能搜
func TestIPIntelMatchASNPure(t *testing.T) {
	b := ipIntelSrc{net: NetInfo{ASN: 13335, ASName: "Cloudflare"}}
	for _, q := range []string{"as13335", "13335", "as133", "cloudflare"} {
		if !ipIntelMatch(b, q) {
			t.Errorf("搜 %q 应命中 AS13335", q)
		}
	}
	for _, q := range []string{"as13336", "as3335x"} {
		if ipIntelMatch(b, q) {
			t.Errorf("搜 %q 不该命中 AS13335", q)
		}
	}
	if ipIntelMatch(ipIntelSrc{}, "as") {
		t.Error("没有 AS 号的来源不该被「as」命中")
	}
}
