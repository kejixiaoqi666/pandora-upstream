package clientinput

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const mihomoFixture = `name: fixture
type: hy3
server: node.example.test
port: 443
password: '  public credential  '
sni: tls.example.test
skip-cert-verify: false
udp: true
pandora:
  caps: fec
  fec_group: 8
`
const singboxFixture = `{"tag":"fixture","type":"hy3","server":"node.example.test","server_port":443,"password":"  public credential  ","tls":{"enabled":true,"server_name":"tls.example.test","insecure":false},"pandora":{"caps":"fec","fec_group":8}}`

func TestEquivalentNodes(t *testing.T) {
	var want Node
	for i, tc := range []struct{ format, text string }{{"mihomo", mihomoFixture}, {"clash-meta", mihomoFixture}, {"sing-box", singboxFixture}} {
		n, err := Decode(tc.format, strings.NewReader(tc.text))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			want = n
		}
		var settings struct {
			Password string `json:"password"`
		}
		if json.Unmarshal(n.Settings, &settings) != nil || !reflect.DeepEqual(n, want) || settings.Password != "  public credential  " {
			t.Fatal("格式转换或口令字节不一致")
		}
	}
}

func TestRejectedFields(t *testing.T) {
	cases := []struct{ format, text string }{
		{"mihomo", strings.ReplaceAll(mihomoFixture, "port: 443", "port: 443.5")},
		{"mihomo", strings.ReplaceAll(mihomoFixture, "port: 443", "port: 65536")},
		{"mihomo", strings.ReplaceAll(mihomoFixture, "caps: fec", "caps: mp")},
		{"mihomo", mihomoFixture + "fingerprint: chrome\n"},
		{"mihomo", mihomoFixture + "server: other.example.test\n"},
		{"mihomo", mihomoFixture + "---\nname: other\n"},
		{"mihomo", strings.ReplaceAll(mihomoFixture, "udp: true", "udp: false")},
		{"mihomo", "proxies:\n  - name: fixture\n    type: hy3\n"},
		{"sing-box", strings.ReplaceAll(singboxFixture, "443", "443.5")},
		{"sing-box", strings.ReplaceAll(singboxFixture, `"enabled":true`, `"enabled":false`)},
		{"sing-box", strings.ReplaceAll(singboxFixture, `"enabled":true`, `"enabled":true,"certificate_public_key_sha256":["invalid"]`)},
		{"sing-box", strings.ReplaceAll(singboxFixture, `"server_port":443`, `"server_port":443,"server_port":444`)},
		{"sing-box", singboxFixture + `{}`},
		{"xray", `{}`},
		{"unknown", mihomoFixture},
		{"mihomo", strings.Repeat("x", (1<<20)+1)},
	}
	for _, tc := range cases {
		if _, err := Decode(tc.format, strings.NewReader(tc.text)); err == nil {
			t.Errorf("接受非法 %s 节点: %.100s", tc.format, tc.text)
		}
	}
}
