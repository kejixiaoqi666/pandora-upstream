package httpstream

import (
	"strings"
	"testing"
)

func TestParseH2Transport(t *testing.T) {
	path, hosts, err := ParseH2Transport(map[string]any{})
	if err != nil || path != "/" || len(hosts) != 0 {
		t.Fatalf("缺省应是 / 且不查 host，得到 %q %v %v", path, hosts, err)
	}
	path, hosts, err = ParseH2Transport(map[string]any{"path": " /h2tun ", "host": "a.example.com, b.example.com ,,"})
	if err != nil || path != "/h2tun" || len(hosts) != 2 || hosts[0] != "a.example.com" || hosts[1] != "b.example.com" {
		t.Fatalf("path/host 解析错误：%q %v %v", path, hosts, err)
	}
	// h2 不像 ws 那样用 server_name 兜底 host：没配 host 就不查 :authority
	if _, hosts, _ = ParseH2Transport(map[string]any{"server_name": "sni.example.com"}); len(hosts) != 0 {
		t.Fatalf("h2 不应拿 server_name 当 host，得到 %v", hosts)
	}
	bad := map[string]map[string]any{
		"path 不以 / 开头": {"path": "h2tun"},
		"path 含换行":     {"path": "/a\r\nX: y"},
		"path 太长":      {"path": "/" + strings.Repeat("a", h2MaxPathBytes)},
		"host 含换行":     {"host": "a.example.com\r\nX: y"},
		"host 太多":      {"host": strings.Repeat("a.example.com,", h2MaxHosts+1)},
	}
	for name, raw := range bad {
		if _, _, err := ParseH2Transport(raw); err == nil {
			t.Errorf("%s 应被拒绝", name)
		}
	}
}

func TestIsH2Network(t *testing.T) {
	for _, network := range []string{"h2", "H2", " h2 "} {
		if !IsH2Network(network) {
			t.Errorf("%q 应是 h2", network)
		}
	}
	for _, network := range []string{"", "tcp", "grpc", "http", "xhttp", "h3"} {
		if IsH2Network(network) {
			t.Errorf("%q 不该是 h2", network)
		}
	}
}
