package service

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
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
