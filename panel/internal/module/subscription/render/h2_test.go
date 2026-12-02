package render

import (
	"strings"
	"testing"
)

// h2 没有加密承载就没有客户端能连：存量里的 tls=false 节点要在每种格式里被跳过，而不是发一条连不上的出站。
func TestH2WithoutEncryptionIsSkippedEverywhere(t *testing.T) {
	// trojan 没有不加密的形态（parseStream 恒为 TLS），不在这里。
	for _, nodeType := range []string{"vless", "vmess"} {
		n := Node{Name: "legacy-" + nodeType, Type: nodeType, Host: "node.example.com", Port: 443, Config: map[string]any{"network": "h2", "path": "/h2"}}
		if _, reason := nodeToClash(n, fixtureUUID, false); !strings.Contains(reason, "h2") {
			t.Errorf("%s clash reason = %q", nodeType, reason)
		}
		if _, reason := nodeToSingbox(n, fixtureUUID); !strings.Contains(reason, "h2") {
			t.Errorf("%s sing-box reason = %q", nodeType, reason)
		}
		if _, reason := nodeToURI(n, fixtureUUID); !strings.Contains(reason, "h2") {
			t.Errorf("%s uri reason = %q", nodeType, reason)
		}
	}
}

// mihomo 的 trojan 出站只认 ws / grpc（官方 v1.19.32 实测），h2 一律跳过；sing-box 与 URI 照常。
func TestH2TrojanSkippedOnlyForMihomo(t *testing.T) {
	n := Node{Name: "t", Type: "trojan", Host: "node.example.com", Port: 443, Config: map[string]any{"network": "h2", "path": "/h2", "tls": true}}
	if _, reason := nodeToClash(n, fixtureUUID, false); !strings.Contains(reason, "trojan") {
		t.Errorf("clash should skip trojan h2, reason = %q", reason)
	}
	if out, reason := nodeToSingbox(n, fixtureUUID); out == nil {
		t.Errorf("sing-box should render trojan h2, reason = %q", reason)
	}
	if uri, reason := nodeToURI(n, fixtureUUID); uri == "" || !strings.Contains(uri, "type=h2") {
		t.Errorf("uri should render trojan h2: %q %q", uri, reason)
	}
}

// 没配 Host 时订阅显式写节点地址：节点端没配 host 就不查 :authority，配了的话订阅里就是同一个值。
func TestH2HostFallsBackToNodeAddress(t *testing.T) {
	n := Node{Name: "v", Type: "vmess", Host: "node.example.com", Port: 443, Config: map[string]any{"network": "h2", "tls": true}}
	p, reason := nodeToClash(n, fixtureUUID, false)
	if p == nil {
		t.Fatalf("skipped: %s", reason)
	}
	opts, _ := p["h2-opts"].(map[string]any)
	hosts, _ := opts["host"].([]string)
	if len(hosts) != 1 || hosts[0] != "node.example.com" || opts["path"] != "/" {
		t.Fatalf("h2-opts = %#v", opts)
	}
}
