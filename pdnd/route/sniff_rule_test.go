package route

import (
	"net/netip"
	"testing"
)

// 按需嗅探的判定：app_protocol 匹配器，以及 NeedsSniff 只在「结果取决于嗅探」的规则排在确定命中之前时为真。

func TestAppProtocolMatcher(t *testing.T) {
	e := mustEngine(t, []RawRule{
		{Matcher: map[string]any{"app_protocol": []any{"BitTorrent", "quic"}}, OutboundTag: "block"},
	}, "direct")
	cases := []struct {
		app, want string
	}{
		{"bittorrent", "block"},
		{"quic", "block"},
		{"tls", "direct"},
		{"", "direct"}, // 没嗅探或没认出：不命中
	}
	for _, c := range cases {
		if got := e.Match(Meta{AppProtocol: c.app, Network: "tcp"}); got != c.want {
			t.Errorf("app_protocol=%q → %s，期望 %s", c.app, got, c.want)
		}
	}
	if _, err := CompileStrict([]RawRule{{Matcher: map[string]any{"app_protocol": "ssh"}, OutboundTag: "block"}},
		map[string]bool{"block": true, "direct": true}, "direct", nil); err == nil {
		t.Fatal("不认识的应用层协议应整表拒收")
	}
}

func TestNeedsSniff(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.9")
	sets := map[string]*RuleSet{
		"domains": mustRuleSet(t, `{"domain_suffix":["example.com"]}`),
		"ips":     mustRuleSet(t, `{"ip_cidr":["198.51.100.0/24"]}`),
		"mixed":   mustRuleSet(t, `{"domain_suffix":["example.com"],"ip_cidr":["198.51.100.0/24"]}`),
	}
	outs := map[string]bool{"direct": true, "block": true, "relay": true}
	engine := func(rules ...RawRule) *Engine {
		t.Helper()
		e, err := CompileStrict(rules, outs, "direct", sets)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	rule := func(m map[string]any, out string) RawRule { return RawRule{Matcher: m, OutboundTag: out} }
	appBT := rule(map[string]any{"app_protocol": "bittorrent"}, "block")
	cases := []struct {
		name string
		e    *Engine
		m    Meta
		want bool
	}{
		{"没有用得上嗅探的规则", engine(rule(map[string]any{"port": 25}, "block"), rule(map[string]any{"ip": "10.0.0.0/8"}, "relay")),
			Meta{IP: ip, Port: 443, Network: "tcp"}, false},
		{"app_protocol 规则", engine(appBT), Meta{IP: ip, Port: 443, Network: "tcp"}, true},
		{"app_protocol 规则、目标是域名也要", engine(appBT), Meta{Domain: "a.example.com", Port: 443, Network: "tcp"}, true},
		{"已经嗅探过", engine(appBT), Meta{IP: ip, Port: 443, Network: "tcp", AppProtocol: "tls"}, false},
		{"前面一条确定命中", engine(rule(map[string]any{"port": 443}, "relay"), appBT), Meta{IP: ip, Port: 443, Network: "tcp"}, false},
		{"前面一条确定不中", engine(rule(map[string]any{"port": 25}, "relay"), appBT), Meta{IP: ip, Port: 443, Network: "tcp"}, true},
		{"app_protocol 规则的其它条件已不中", engine(rule(map[string]any{"app_protocol": "quic", "network": "udp"}, "block")),
			Meta{IP: ip, Port: 443, Network: "tcp"}, false},
		{"兜底规则在前", engine(rule(nil, "relay"), appBT), Meta{IP: ip, Port: 443, Network: "tcp"}, false},
		{"域名规则、目标是 IP", engine(rule(map[string]any{"domain_suffix": "example.com"}, "block")),
			Meta{IP: ip, Port: 443, Network: "tcp"}, true},
		{"域名规则、目标已是域名", engine(rule(map[string]any{"domain_suffix": "example.com"}, "block")),
			Meta{Domain: "a.example.org", Port: 443, Network: "tcp"}, false},
		{"含域名的规则集、目标是 IP", engine(rule(map[string]any{"rule_set": "domains"}, "block")),
			Meta{IP: ip, Port: 443, Network: "udp"}, true},
		{"app_protocol 加域名、客户端给的域名不中", engine(rule(map[string]any{"app_protocol": "tls", "domain_suffix": "example.com"}, "block")),
			Meta{Domain: "a.example.org", Port: 443, Network: "tcp"}, false},
		{"app_protocol 加域名、客户端给的域名命中", engine(rule(map[string]any{"app_protocol": "tls", "domain_suffix": "example.com"}, "block")),
			Meta{Domain: "a.example.com", Port: 443, Network: "tcp"}, true},
		{"含域名的规则集、IP 已落进网段", engine(rule(map[string]any{"rule_set": "mixed"}, "block")),
			Meta{IP: netip.MustParseAddr("198.51.100.9"), Port: 443, Network: "udp"}, false},
		{"只有网段的规则集", engine(rule(map[string]any{"rule_set": "ips"}, "block")),
			Meta{IP: ip, Port: 443, Network: "udp"}, false},
	}
	for _, c := range cases {
		if got := c.e.NeedsSniff(c.m); got != c.want {
			t.Errorf("%s：NeedsSniff = %v，期望 %v", c.name, got, c.want)
		}
	}
}

// 嗅探补上应用层协议与域名之后，Match 与直接给出这些信息时一致：嗅探出的域名走同一条匹配路径（含规则集）。
func TestSniffedMetaMatchesLikeGiven(t *testing.T) {
	sets := map[string]*RuleSet{"domains": mustRuleSet(t, `{"domain_suffix":["example.com"]}`)}
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"app_protocol": "quic", "network": "udp"}, OutboundTag: "relay"},
		{Matcher: map[string]any{"rule_set": "domains"}, OutboundTag: "block"},
	}, map[string]bool{"direct": true, "block": true, "relay": true}, "direct", sets)
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr("203.0.113.9")
	for _, c := range []struct {
		m    Meta
		want string
	}{
		{Meta{IP: ip, Network: "udp", AppProtocol: "quic"}, "relay"},
		{Meta{IP: ip, Network: "tcp", AppProtocol: "tls", Domain: "www.example.com"}, "block"},
		{Meta{IP: ip, Network: "tcp", AppProtocol: "tls", Domain: "www.example.org"}, "direct"},
		{Meta{IP: ip, Network: "tcp"}, "direct"},
	} {
		if got := e.Match(c.m); got != c.want {
			t.Errorf("%+v → %s，期望 %s", c.m, got, c.want)
		}
	}
}
