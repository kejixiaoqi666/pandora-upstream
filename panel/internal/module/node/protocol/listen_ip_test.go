package protocol

import (
	"encoding/json"
	"slices"
	"testing"
)

// 每个协议都收 listen_ip（表单高级参数）；取值口径与节点端一致，面板另不收通配写法。
func TestListenIPAllProtocols(t *testing.T) {
	for _, s := range Schemas() {
		if !slices.Contains(s.AllowedProperties, ListenIPKey) {
			t.Errorf("%s 的 schema 没有 listen_ip", s.NodeType)
		}
		found := false
		for _, f := range s.Fields {
			if f.Path == ListenIPKey {
				found = f.Advanced
			}
		}
		if !found {
			t.Errorf("%s 的表单里 listen_ip 应是高级参数", s.NodeType)
		}
	}

	for _, tc := range []struct {
		value any
		bad   bool
	}{
		{value: ""},
		{value: nil},
		{value: "192.0.2.10"},
		{value: "2001:db8::10"},
		{value: "0.0.0.0", bad: true},
		{value: "::", bad: true},
		{value: "224.0.0.1", bad: true},
		{value: "fe80::1%eth0", bad: true},
		{value: "192.0.2.10:443", bad: true},
		{value: "node.example.test", bad: true},
		{value: 5, bad: true},
	} {
		raw, _ := json.Marshal(map[string]any{"cipher": "aes-256-gcm", ListenIPKey: tc.value})
		_, fields := Validate("shadowsocks", 8388, raw)
		_, flagged := fields["protocol_config."+ListenIPKey]
		if flagged != tc.bad || (!tc.bad && len(fields) > 0) {
			t.Errorf("listen_ip=%v：错误字段 %v，期望拒绝=%v", tc.value, fields, tc.bad)
		}
	}
}

// listen_ip 原样进配置文档顶层（节点端编排层读）。
func TestListenIPKernelConfigPassThrough(t *testing.T) {
	doc := KernelConfig("vless", map[string]any{"network": "tcp", ListenIPKey: "192.0.2.10"})
	if doc[ListenIPKey] != "192.0.2.10" {
		t.Fatalf("配置文档应原样带 listen_ip：%v", doc)
	}
}
