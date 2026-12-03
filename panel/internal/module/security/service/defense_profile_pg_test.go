package service

// 来源画像（defense_profile.go）的 PostgreSQL 集成测试：用真实的上报入库造数据，再读画像。

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/defprofile"
)

type fakeLogins struct {
	mu     sync.Mutex
	counts map[string]int
	err    error
	asked  [][]string
}

func (f *fakeLogins) AccountsByIP(_ context.Context, ips []string, _ time.Time) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, append([]string(nil), ips...))
	return f.counts, f.err
}

func profBucket(now time.Time, src string, scen int, count uint32, inbound string, auth bool) DefenseBucket {
	return DefenseBucket{Source: netip.MustParseAddr(src), Scenario: scen, Count: count, Inbound: inbound,
		FirstAt: now.Add(-50 * time.Second), LastAt: now.Add(-10 * time.Second), Level: 1, Authenticated: auth}
}

func hasEv(r defprofile.Result, code string) (defprofile.Evidence, bool) {
	for _, e := range r.Evidence {
		if e.Code == code {
			return e, true
		}
	}
	return defprofile.Evidence{}, false
}

func TestProfileSourcesPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	s1 := seedTrafficServer(t, ctx, e)
	s2 := seedTrafficServer(t, ctx, e)
	now := svc.now()
	ing := func(server uuid.UUID, seq uint64, bs ...DefenseBucket) {
		t.Helper()
		r := DefenseReport{BootID: "b1", BatchSeq: seq, WindowStart: now.Add(-time.Minute), WindowEnd: now, Buckets: bs,
			Stats: DefenseStats{Mode: "enforce", EffectiveLevels: "L2=enforce"}}
		if err := svc.IngestDefense(ctx, server, r); err != nil {
			t.Fatal(err)
		}
	}
	// 203.0.113.10：两台服务器、多端口 + 探测，七个不同入站；监听层没有标签的一桶不算入站
	var wide []DefenseBucket
	for i := 0; i < 6; i++ {
		wide = append(wide, profBucket(now, "203.0.113.10", 1, 30, fmt.Sprintf("n%d", i), false))
	}
	wide = append(wide, profBucket(now, "203.0.113.10", 9, 4, "n0", false))
	ing(s1, 1, wide...)
	ing(s2, 1, profBucket(now, "203.0.113.10", 5, 20, "m0", false), profBucket(now, "203.0.113.10", 3, 2, "", false))
	// 203.0.113.20：认证成功过
	ing(s1, 2, profBucket(now, "203.0.113.20", 1, 3, "n0", false), profBucket(now, "203.0.113.20", 6, 1, "n0", true))
	// 2001:db8:1:2::：IPv6 /64 来源
	ing(s1, 3, profBucket(now, "2001:db8:1:2::", 2, 5, "n0", false))
	// 203.0.113.30：安静
	ing(s1, 4, profBucket(now, "203.0.113.30", 5, 1, "n0", false))

	logins := &fakeLogins{counts: map[string]int{"203.0.113.30": 2, "203.0.113.10": 7}}
	svc.UseLoginCorroboration(logins)

	got := svc.ProfileSources(ctx, []string{"203.0.113.10", "203.0.113.20", "2001:db8:1:2::/64", "203.0.113.30", "not-an-ip", "203.0.113.99", "2001:db8:1:2:aaaa::1"})
	if len(got) != 6 {
		t.Fatalf("非法地址跳过，其余各有一份画像：%d", len(got))
	}
	a := got["203.0.113.10"]
	for _, code := range []string{"multi_port", "probe_traffic", "server_spread", "scenario_variety", "inbound_spread"} {
		if _, ok := hasEv(a, code); !ok {
			t.Errorf("203.0.113.10 缺证据 %s：%+v", code, a.Evidence)
		}
	}
	if a.Features.Servers != 2 || a.Features.Inbounds != 7 {
		t.Fatalf("特征：服务器 %d、入站 %d", a.Features.Servers, a.Features.Inbounds)
	}
	if ev, ok := hasEv(a, "panel_shared"); !ok || ev.Points != 0 {
		t.Fatalf("7 个账号登录过面板是共享出口，不降分：%+v", a.Evidence)
	}
	if _, ok := hasEv(a, "panel_login"); ok {
		t.Fatal("共享出口不该有 panel_login")
	}
	if ev, ok := hasEv(got["203.0.113.20"], "node_authenticated"); !ok || ev.Points >= 0 {
		t.Fatalf("节点上认证成功过要降分：%+v", got["203.0.113.20"].Evidence)
	}
	if ev, ok := hasEv(got["203.0.113.30"], "panel_login"); !ok || ev.Points != -30 {
		t.Fatalf("2 个账号登录过面板要降分：%+v", got["203.0.113.30"].Evidence)
	}
	if _, ok := hasEv(got["203.0.113.99"], "multi_port"); ok || got["203.0.113.99"].Score != 0 || got["203.0.113.99"].Features.ActiveHours != 0 {
		t.Fatalf("没有任何信号的来源应是 0 分：%+v", got["203.0.113.99"])
	}
	v6 := got["2001:db8:1:2::/64"]
	if v6.Features.ActiveHours != 1 {
		t.Fatalf("IPv6 /64 来源要能读到信号：%+v", v6.Features)
	}
	if other := got["2001:db8:1:2:aaaa::1"]; other.Features.ActiveHours != 1 || other.Score != v6.Score {
		t.Fatalf("同一 /64 里的别的地址应落到同一个来源键：%+v", other)
	}
	if _, ok := hasEv(got["203.0.113.99"], "panel_login"); ok {
		t.Fatal("问过审计但没有账号时不该有面板佐证")
	}
	if a.Score <= got["203.0.113.30"].Score || a.Score < 40 {
		t.Fatalf("多端口多服务器的评分应明显更高：%d vs %d", a.Score, got["203.0.113.30"].Score)
	}
	// 只向审计问 IPv4，且去重
	if len(logins.asked) != 1 {
		t.Fatalf("只该问一次：%v", logins.asked)
	}
	for _, ip := range logins.asked[0] {
		if netip.MustParseAddr(ip).Is6() {
			t.Fatalf("IPv6 /64 来源不该拿去对审计里的完整 IP：%v", logins.asked)
		}
	}
}

// 佐证读失败或没装配：画像照出，只是没有面板佐证；不报错。
func TestProfileSourcesWithoutCorroborationPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	s1 := seedTrafficServer(t, ctx, e)
	now := svc.now()
	r := DefenseReport{BootID: "b1", BatchSeq: 1, WindowStart: now.Add(-time.Minute), WindowEnd: now,
		Buckets: []DefenseBucket{profBucket(now, "203.0.113.10", 9, 4, "n0", false)}, Stats: DefenseStats{Mode: "enforce"}}
	if err := svc.IngestDefense(ctx, s1, r); err != nil {
		t.Fatal(err)
	}
	for name, l := range map[string]LoginCorroboration{"not wired": nil, "failing": &fakeLogins{err: errors.New("boom")}} {
		svc.logins = l
		out := svc.ProfileSources(ctx, []string{"203.0.113.10"})
		p, ok := out["203.0.113.10"]
		if !ok {
			t.Fatalf("%s：应仍有画像", name)
		}
		if _, ok := hasEv(p, "panel_login"); ok {
			t.Fatalf("%s：不该有面板佐证", name)
		}
		if _, ok := hasEv(p, "multi_port"); !ok {
			t.Fatalf("%s：行为证据要在", name)
		}
	}
}

// 一次最多处理 200 个来源；空输入不查库。
func TestProfileSourcesCapPG(t *testing.T) {
	svc, _, ctx, _ := newDefenseSettingsEnv(t)
	var in []string
	for i := 0; i < defenseProfileMaxSources+50; i++ {
		in = append(in, fmt.Sprintf("10.%d.%d.1", i/250, i%250))
	}
	if out := svc.ProfileSources(ctx, in); len(out) != defenseProfileMaxSources {
		t.Fatalf("应截到 %d：%d", defenseProfileMaxSources, len(out))
	}
	if out := svc.ProfileSources(ctx, nil); len(out) != 0 {
		t.Fatal("空输入应空")
	}
}

// 总览的来源排行带画像。
func TestDefenseOverviewCarriesRiskPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	s1 := seedTrafficServer(t, ctx, e)
	now := svc.now()
	r := DefenseReport{BootID: "b1", BatchSeq: 1, WindowStart: now.Add(-time.Minute), WindowEnd: now,
		Buckets: []DefenseBucket{profBucket(now, "203.0.113.10", 9, 40, "n0", false), profBucket(now, "2001:db8:1:2::", 2, 5, "n0", false)},
		Stats:   DefenseStats{Mode: "enforce"}}
	if err := svc.IngestDefense(ctx, s1, r); err != nil {
		t.Fatal(err)
	}
	v, err := svc.DefenseOverview(ctx, 24)
	if err != nil || len(v.Sources) != 2 {
		t.Fatalf("%v %+v", err, v.Sources)
	}
	for _, s := range v.Sources {
		if s.Risk == nil {
			t.Fatalf("%s 应带画像", s.Source)
		}
	}
	if v.Sources[0].Source != "203.0.113.10" {
		t.Fatalf("排行 %+v", v.Sources)
	}
	if _, ok := hasEv(*v.Sources[0].Risk, "multi_port"); !ok {
		t.Fatalf("%+v", v.Sources[0].Risk.Evidence)
	}
}

// 画像回看 30 天：10 天前的信号要算进来，40 天前的不算。
func TestProfileSourcesWindowPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	s1 := seedTrafficServer(t, ctx, e)
	now := svc.now()
	r := DefenseReport{BootID: "b1", BatchSeq: 1, WindowStart: now.Add(-time.Minute), WindowEnd: now, Stats: DefenseStats{Mode: "enforce"},
		Buckets: []DefenseBucket{profBucket(now, "203.0.113.31", 9, 4, "n0", false), profBucket(now, "203.0.113.32", 9, 4, "n0", false)}}
	if err := svc.IngestDefense(ctx, s1, r); err != nil {
		t.Fatal(err)
	}
	e.mustExec(t, ctx, `UPDATE node_defense_hourly SET hour_start = hour_start - interval '10 days' WHERE source = '203.0.113.31'`)
	e.mustExec(t, ctx, `UPDATE node_defense_hourly SET hour_start = hour_start - interval '40 days' WHERE source = '203.0.113.32'`)
	got := svc.ProfileSources(ctx, []string{"203.0.113.31", "203.0.113.32"})
	if got["203.0.113.31"].Features.ActiveHours != 1 {
		t.Fatalf("10 天前的要算：%+v", got["203.0.113.31"].Features)
	}
	if got["203.0.113.32"].Features.ActiveHours != 0 {
		t.Fatalf("40 天前的不算：%+v", got["203.0.113.32"].Features)
	}
}

// 节点报的子原因与凭据数一路走到画像：同一小时按入站拆成多行时，凭据数取最大而不是相加，事件数相加。
func TestProfileSourcesCredentialsAndRealityDetailPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	s1 := seedTrafficServer(t, ctx, e)
	now := svc.now()
	rot1 := profBucket(now, "203.0.113.41", 6, 30, "n0", false)
	rot1.DistinctCredentials = 6
	rot2 := profBucket(now, "203.0.113.41", 6, 30, "n1", false)
	rot2.DistinctCredentials = 9
	stale := profBucket(now, "203.0.113.42", 6, 25, "n0", false)
	stale.DistinctCredentials = 1
	notTLS := profBucket(now, "203.0.113.43", 1, 4, "n0", false)
	notTLS.Detail = defprofile.RealityDetailNotTLS
	sni := profBucket(now, "203.0.113.43", 1, 2, "n0", false)
	sni.Detail = defprofile.RealityDetailSNI
	r := DefenseReport{BootID: "b1", BatchSeq: 1, WindowStart: now.Add(-time.Minute), WindowEnd: now, Stats: DefenseStats{Mode: "enforce"},
		Buckets: []DefenseBucket{rot1, rot2, stale, notTLS, sni}}
	if err := svc.IngestDefense(ctx, s1, r); err != nil {
		t.Fatal(err)
	}
	got := svc.ProfileSources(ctx, []string{"203.0.113.41", "203.0.113.42", "203.0.113.43"})
	rot := got["203.0.113.41"]
	if ev, ok := hasEv(rot, "cred_rotate"); !ok || ev.Points != 25 || rot.Features.CredentialsMax != 9 || rot.Features.AuthFailEvents != 60 {
		t.Fatalf("轮换凭据：%+v %+v", rot.Features, rot.Evidence)
	}
	if rot.Features.ActiveHours != 1 || rot.Features.PeakPerHour != 60 {
		t.Fatalf("按入站拆开的行要合回同一小时：%+v", rot.Features)
	}
	if ev, ok := hasEv(got["203.0.113.42"], "cred_stale"); !ok || ev.Points != 0 {
		t.Fatalf("同一凭据反复失败：%+v", got["203.0.113.42"].Evidence)
	}
	re := got["203.0.113.43"]
	if _, ok := hasEv(re, "reality_not_tls"); !ok || re.Features.RealityNotTLS != 4 || re.Features.RealitySNI != 2 {
		t.Fatalf("REALITY 子原因：%+v %+v", re.Features, re.Evidence)
	}
	if _, ok := hasEv(re, "reality_sni"); !ok {
		t.Fatalf("SNI 不对：%+v", re.Evidence)
	}
}
