package kernel

import (
	"testing"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

// 代理类出站带 send_through：另建绑了源 IP 的直连当上游拨号器，键从交给构造函数的 settings 里去掉；
// direct 原样交下去由它自己读；非法值整表拒绝。
func TestUpstreamDialerSendThrough(t *testing.T) {
	shared := outbound.NewDirect("direct", "", nil)

	socks := core.Outbound{Tag: "up", Type: "socks", Settings: map[string]any{"server": "192.0.2.1", "server_port": 1080, "send_through": "192.0.2.9"}}
	dialer, settings, err := upstreamDialer(socks, shared)
	if err != nil {
		t.Fatal(err)
	}
	if dialer == outbound.Dialer(shared) {
		t.Fatal("带 send_through 的代理出站应换成绑了源 IP 的拨号器")
	}
	if _, kept := settings["send_through"]; kept || settings["server"] != "192.0.2.1" {
		t.Fatalf("settings 应去掉 send_through、保留其余键：%v", settings)
	}
	if _, still := socks.Settings["send_through"]; !still {
		t.Fatal("不能改动原配置的 settings")
	}

	plain := core.Outbound{Tag: "p", Type: "socks", Settings: map[string]any{"server": "192.0.2.1"}}
	if dialer, _, _ := upstreamDialer(plain, shared); dialer != outbound.Dialer(shared) {
		t.Fatal("没配 send_through 应沿用共享直连")
	}

	direct := core.Outbound{Tag: "d", Type: "direct", Settings: map[string]any{"send_through": "192.0.2.9"}}
	if _, settings, _ := upstreamDialer(direct, shared); settings["send_through"] != "192.0.2.9" {
		t.Fatal("direct 的 send_through 应原样交给它自己")
	}

	bad := core.Outbound{Tag: "b", Type: "socks", Settings: map[string]any{"server": "192.0.2.1", "send_through": "0.0.0.0"}}
	if _, _, err := upstreamDialer(bad, shared); err == nil {
		t.Fatal("非法 send_through 应拒绝")
	}
	if _, err := Build(&core.Routing{Outbounds: []core.Outbound{bad}}); err == nil {
		t.Fatal("非法 send_through 应让整份分流被拒")
	}
	rt, err := Build(&core.Routing{Outbounds: []core.Outbound{socks, direct}})
	if err != nil {
		t.Fatal(err)
	}
	_ = rt.Close()
}
