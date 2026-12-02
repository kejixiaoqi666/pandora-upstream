package render

import (
	"reflect"
	"strings"
	"testing"
)

const hopTestUUID = "5c0e5a43-9d55-4f5e-a3c7-1a0de0f1b399"

func hopTestNode() Node {
	return Node{Name: "hy2-hop", Type: "hysteria2", Host: "node.example.com", Port: 443, Config: map[string]any{
		"network": "udp", "cert_mode": "self", "ignore_client_bandwidth": true,
		"client_bbr_profile": "aggressive",
		"hop_ports":          "20000-20050, 20060",
		"hop_interval":       "1m",
	}}
}

// Clash Meta：ports 带上主端口、区间用横线；hop-interval 是整秒数（mihomo 不认 "30s"）。
func TestClashHy2Hop(t *testing.T) {
	p, reason := nodeToClash(hopTestNode(), hopTestUUID, false)
	if p == nil {
		t.Fatal(reason)
	}
	if p["ports"] != "443,20000-20050,20060" {
		t.Errorf("ports = %v", p["ports"])
	}
	if p["hop-interval"] != 60 {
		t.Errorf("hop-interval = %#v，要整数秒", p["hop-interval"])
	}
	if p["port"] != 443 || p["bbr-profile"] != "aggressive" {
		t.Errorf("port/bbr-profile: %+v", p)
	}

	n := hopTestNode()
	n.Config["hop_interval"] = ""
	p, _ = nodeToClash(n, hopTestUUID, false)
	if _, ok := p["hop-interval"]; ok {
		t.Errorf("没填间隔不该写 hop-interval: %+v", p)
	}

	n.Config["hop_ports"] = "20000-x"
	p, _ = nodeToClash(n, hopTestUUID, false)
	if _, ok := p["ports"]; ok {
		t.Errorf("读不懂的跳跃端口整组不出: %+v", p)
	}
}

// sing-box：只给 1.11+ 内核；server_ports 用冒号区间、带主端口，并删掉互斥的 server_port。
func TestSingboxHy2Hop(t *testing.T) {
	cases := []struct {
		ua   string
		want bool
	}{
		{"SFA/1.11.0 (1; sing-box 1.11.0; language zh_CN)", true},
		{"SFI/1.14.2 (614; sing-box 1.14.2; language zh_CN)", true},
		{"SFA/1.10.7 (1; sing-box 1.10.7)", false},
		{"Hiddify/2.0", false},
		{"", false},
	}
	for _, c := range cases {
		n := hopTestNode()
		o, reason := nodeToSingbox(n, hopTestUUID)
		if o == nil {
			t.Fatal(reason)
		}
		singboxHy2Hop(o, n, c.ua)
		_, hasPorts := o["server_ports"]
		_, hasPort := o["server_port"]
		if hasPorts != c.want || hasPort == c.want {
			t.Fatalf("%q: server_ports=%v server_port=%v", c.ua, o["server_ports"], o["server_port"])
		}
		if !c.want {
			if _, ok := o["hop_interval"]; ok {
				t.Fatalf("%q 不该写 hop_interval", c.ua)
			}
			continue
		}
		if got := o["server_ports"]; !reflect.DeepEqual(got, []string{"443:443", "20000:20050", "20060:20060"}) {
			t.Errorf("server_ports = %#v", got)
		}
		if o["hop_interval"] != "60s" {
			t.Errorf("hop_interval = %#v", o["hop_interval"])
		}
	}
}

// 整份 sing-box 订阅按 UA 走同一个门：1.11+ 出 server_ports，认不出的客户端只有主端口。
func TestRenderSingboxHy2HopByUA(t *testing.T) {
	for ua, want := range map[string]bool{"SFA/1.12.1 (1; sing-box 1.12.1)": true, "sing-box 1.10.0": false} {
		rc := renderCtx{uuid: hopTestUUID, ua: ua}
		rc.nodes = []Node{hopTestNode()}
		body, _, n := renderSingbox(rc)
		if n != 1 {
			t.Fatalf("%q: 节点数 %d", ua, n)
		}
		if got := strings.Contains(string(body), `"server_ports"`); got != want {
			t.Fatalf("%q: server_ports 出现=%v，要 %v", ua, got, want)
		}
	}
}

// hysteria2:// 链接与 Stash：没有确认过的写法，跳跃端口一律不出。
func TestHy2HopNotRenderedForUnconfirmedFormats(t *testing.T) {
	uri, reason := nodeToURI(hopTestNode(), hopTestUUID)
	if reason != "" {
		t.Fatal(reason)
	}
	for _, bad := range []string{"mport", "hop_interval", "20000"} {
		if strings.Contains(uri, bad) {
			t.Errorf("URI 带了 %q: %s", bad, uri)
		}
	}
	p, reason := nodeToStash(hopTestNode(), hopTestUUID)
	if p == nil {
		t.Fatal(reason)
	}
	if _, ok := p["ports"]; ok {
		t.Errorf("Stash 带了 ports: %+v", p)
	}
	if _, ok := p["hop-interval"]; ok {
		t.Errorf("Stash 带了 hop-interval: %+v", p)
	}
}
