package service

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// failingInfra 让读自家服务器地址失败，其余端口照旧。
type failingInfra struct{ *testNodes }

func (failingInfra) DefenseInfraExactAddrs(context.Context) ([]string, error) {
	return nil, errors.New("读库失败")
}

// 自家精确地址从真表装配：服务器的实际地址与单地址的「自己的机器」标记放过网段拉黑；
// 节点 IPv6 的 /64 与网段标记里的别的地址照拦；读自家地址失败的那一轮不沿用旧的豁免。
func TestIPDenyOwnExactFromTablesPG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	srv := seedTrafficServer(t, ctx, e)
	e.mustExec(t, ctx, `UPDATE servers SET public_ipv4 = '198.51.100.7', public_ipv6 = '2001:db8:aaaa:1::7' WHERE id = ?`, srv)
	// 动态地址的服务器：解析不出 DDNS 域名时库里的旧 IP 不算自家精确地址（测试的节点端口不解析域名）
	home := seedTrafficServer(t, ctx, e)
	e.mustExec(t, ctx, `UPDATE servers SET public_ipv4 = '198.51.100.20', ddns_host = 'home.example.com' WHERE id = ?`, home)
	for _, p := range []string{"203.0.0.0/16", "192.0.2.9/32"} {
		if ok, err := svc.repo.InsertOwnSource(ctx, repo.OwnSourceRow{ID: uuid.New(), Prefix: p, Note: "自家", CreatedAt: svc.now()}); err != nil || !ok {
			t.Fatalf("登记自家标记 %s：%v %v", p, ok, err)
		}
	}
	if _, err := svc.AddRules(ctx, AddRulesInput{Kind: KindIP, Action: ActionDeny, Scope: ScopeAll,
		Values: []string{"198.51.100.0/24", "2001:db8:aaaa::/48", "203.0.113.0/24", "192.0.2.0/24"}}); err != nil {
		t.Fatal(err)
	}
	in, err := svc.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in.Mode = ModeEnforce
	if _, err := svc.SaveSettings(ctx, in, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]string{
		"198.51.100.7":       DecisionPass,  // 服务器 IPv4
		"198.51.100.8":       DecisionBlock, // 同网段的别人
		"198.51.100.20":      DecisionBlock, // DDNS 服务器库里的旧 IP
		"2001:db8:aaaa:1::7": DecisionPass,  // 服务器 IPv6 的实际地址
		"2001:db8:aaaa:1::8": DecisionBlock, // 服务器 IPv6 同一个 /64 里的别的地址
		"192.0.2.9":          DecisionPass,  // 单地址的标记
		"192.0.2.10":         DecisionBlock,
		"203.0.113.5":        DecisionBlock, // 落在 /16 网段标记里，不豁免
	} {
		if got := svc.Check(ctx, ScopeSubscription, ip, "clash.meta/1.18", ""); got != want {
			t.Fatalf("%s：应 %s，得 %s", ip, want, got)
		}
	}

	svc.UseDefenseNodes(failingInfra{e.nodes})
	if err := svc.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if got := svc.Check(ctx, ScopeSubscription, "198.51.100.7", "clash.meta/1.18", ""); got != DecisionBlock {
		t.Fatalf("读自家地址失败的那一轮不该沿用豁免：得 %s", got)
	}
	if !svc.snap.Load().ownIPs.has(netip.MustParseAddr("198.51.100.7")) {
		t.Fatal("宽的自家集合（评分、限流用）读失败时照旧沿用上一份")
	}
}

// 判定后自家地址换了，也按当时的地址算。未下发、归属不明和同一来源当天重复拉取不能充当成功样本。
func TestCloudPullSummaryPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	s := e.svc
	alerts := &fakeAlerter{}
	s.UseAlerter(alerts)
	core, logs := observer.New(zap.InfoLevel)
	ctx = plog.With(ctx, zap.New(core))
	now := s.clock().Add(5 * time.Second)
	s.now = func() time.Time { return now }
	srv := seedTrafficServer(t, ctx, e)
	e.mustExec(t, ctx, `UPDATE servers SET public_ipv4 = '203.0.113.7', public_ipv6 = '2001:db8:1::7' WHERE id = ?`, srv)
	e.loadIntel(t, "203.0.113.0\t203.0.113.255\t64501\tCN\tTENCENT\n"+
		"2001:db8:1::8\t2001:db8:1:1::8\t64502\tCN\tALIBABA\n")
	if err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	s.checkAlerts(ctx)
	logs.TakeAll()
	const ua, token = "clash.meta/1.18", "tok-aaaaaaaaaaaa"
	s.CheckPull(ctx, "203.0.113.7", ua, token) // 没下发
	_, delivered := s.CheckPull(ctx, "203.0.113.7", ua, token)
	for _, ip := range []string{"2001:db8:1::7", "203.0.113.8", "203.0.113.8", "2001:db8:1::8", "2001:db8:1:1::8"} {
		deliverCloudPull(s, ctx, ip, ua, token)
	}
	e.mustExec(t, ctx, `UPDATE servers SET public_ipv4 = '192.0.2.1', public_ipv6 = NULL WHERE id = ?`, srv)
	if err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if delivered != nil {
		delivered()
	}
	s.checkAlerts(ctx)
	if len(alerts.got) != 3 {
		t.Fatalf("同段两条、异段一条，自家不告，得到 %d 条", len(alerts.got))
	}
	// 第一轮稍晚，下一分钟不能因为距上一轮不足 60 秒就跳过。
	for range 2 {
		now = now.Truncate(time.Minute).Add(time.Minute)
		s.checkAlerts(ctx)
	}
	rows := logs.FilterMessage("云来源告警汇总").All()
	if len(rows) != 2 {
		t.Fatalf("有样本和空窗口应各有一份汇总，得到 %d 份", len(rows))
	}
	for key, want := range map[string]int64{"own_cloud_skipped": 1, "own_unknown": 1, "near_recorded": 2, "recorded": 3} {
		if rows[0].ContextMap()[key] != want || rows[1].ContextMap()[key] != int64(0) {
			t.Errorf("%s 应为 %d、0，得到 %v、%v", key, want, rows[0].ContextMap()[key], rows[1].ContextMap()[key])
		}
	}
}
