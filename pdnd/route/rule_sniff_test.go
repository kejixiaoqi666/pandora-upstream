package route

import (
	"net/netip"
	"strings"
	"testing"
)

func TestNeedsSniff(t *testing.T) {
	outs := map[string]bool{"proxy": true, "block": true, "direct": true}
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"port": 25}, OutboundTag: "block"},
		{Matcher: map[string]any{"domain_suffix": "example.com"}, OutboundTag: "proxy"},
		{Matcher: map[string]any{"app_protocol": "bittorrent"}, OutboundTag: "block"},
	}, outs, "direct", nil)
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr("198.51.100.7")
	for name, c := range map[string]struct {
		m    Meta
		want bool
	}{
		"前面的规则已确定":      {Meta{IP: ip, Port: 25, Network: "tcp"}, false},
		"只有 IP":         {Meta{IP: ip, Port: 443, Network: "tcp"}, true},
		"域名已命中":         {Meta{Domain: "a.example.com", Port: 443, Network: "tcp"}, false},
		"域名未命中看应用层":     {Meta{Domain: "other.test", Port: 443, Network: "tcp"}, true},
		"UDP 也嗅探（QUIC）": {Meta{IP: ip, Port: 443, Network: "udp"}, true},
		"已有应用层协议":       {Meta{IP: ip, Port: 443, Network: "tcp", AppProtocol: "tls"}, false},
	} {
		if got := e.NeedsSniff(c.m); got != c.want {
			t.Errorf("%s：NeedsSniff=%v，要 %v", name, got, c.want)
		}
	}

	// 只有 IP 类条件：永远不嗅探
	ipOnly, _ := CompileStrict([]RawRule{{Matcher: map[string]any{"ip": "10.0.0.0/8"}, OutboundTag: "block"}}, outs, "direct", nil)
	if ipOnly.NeedsSniff(Meta{IP: ip, Port: 443, Network: "tcp"}) {
		t.Error("只有网段规则不该嗅探")
	}

	// 规则集：只有网段的不嗅探，带域名的要嗅探；IP 已命中的不嗅探
	cidrSet, _ := CompileRuleSet([]byte(`{"ip_cidr":["203.0.113.0/24"]}`))
	mixed, _ := CompileRuleSet([]byte(`{"domain_suffix":["example.org"],"ip_cidr":["203.0.113.0/24"]}`))
	sets := map[string]*RuleSet{"c": cidrSet, "m": mixed}
	for name, want := range map[string]bool{"c": false, "m": true} {
		e, err := CompileStrict([]RawRule{{Matcher: map[string]any{"rule_set": name}, OutboundTag: "proxy"}}, outs, "direct", sets)
		if err != nil {
			t.Fatal(err)
		}
		if got := e.NeedsSniff(Meta{IP: ip, Port: 443, Network: "tcp"}); got != want {
			t.Errorf("规则集 %s：NeedsSniff=%v，要 %v", name, got, want)
		}
		if e.NeedsSniff(Meta{IP: netip.MustParseAddr("203.0.113.5"), Port: 443, Network: "tcp"}) {
			t.Errorf("规则集 %s：IP 已命中不该嗅探", name)
		}
	}
}

func TestAppProtocolMatcher(t *testing.T) {
	outs := map[string]bool{"block": true, "direct": true}
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"app_protocol": []any{"BitTorrent", "http"}, "port": "80-8080"}, OutboundTag: "block"},
	}, outs, "direct", nil)
	if err != nil {
		t.Fatal(err)
	}
	for proto, want := range map[string]string{"bittorrent": "block", "http": "block", "tls": "direct", "": "direct"} {
		if got := e.Match(Meta{Port: 443, Network: "tcp", AppProtocol: proto}); got != want {
			t.Errorf("app_protocol=%q → %s，要 %s", proto, got, want)
		}
	}
	if got := e.Match(Meta{Port: 22, Network: "tcp", AppProtocol: "http"}); got != "direct" {
		t.Errorf("端口不符仍命中：%s", got)
	}
	_, err = CompileStrict([]RawRule{{Matcher: map[string]any{"app_protocol": "ssh"}, OutboundTag: "block"}}, outs, "direct", nil)
	if err == nil || !strings.Contains(err.Error(), "app_protocol") {
		t.Fatalf("不认识的取值应拒绝：%v", err)
	}
}
