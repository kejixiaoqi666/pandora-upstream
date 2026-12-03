package protocol

import (
	"encoding/json"
	"slices"
	"testing"
)

// 每个协议都收 listen_ip（表单高级参数）；取值口径与节点端 listenIPFrom 一致，另拒通配地址（留空即全部地址）。
func TestListenIPAllProtocols(t *testing.T) {
	for _, s := range Schemas() {
		if !slices.Contains(s.AllowedProperties, ListenIPKey) {
			t.Errorf("%s 的 schema 没有 %s", s.NodeType, ListenIPKey)
		}
		advanced := false
		for _, f := range s.Fields {
			if f.Path == ListenIPKey {
				advanced = f.Advanced
			}
		}
		if !advanced {
			t.Errorf("%s 的表单里 %s 应是高级参数", s.NodeType, ListenIPKey)
		}
	}

	for _, tc := range []struct {
		value any
		bad   bool
	}{
		{value: nil},
		{value: ""},
		{value: " 203.0.113.9 "},
		{value: "2001:db8::9"},
		{value: "::ffff:203.0.113.9"},
		{value: "0.0.0.0", bad: true},
		{value: "::", bad: true},
		{value: "224.0.0.1", bad: true},
		{value: "fe80::1%eth0", bad: true},
		{value: "fe80::1", bad: true},
		{value: "169.254.0.9"},
		{value: "203.0.113.9:443", bad: true},
		{value: "example.com", bad: true},
		{value: 1, bad: true},
	} {
		raw, _ := json.Marshal(map[string]any{"cipher": "aes-256-gcm", ListenIPKey: tc.value})
		_, fields := Validate("shadowsocks", 8388, raw)
		_, flagged := fields["protocol_config."+ListenIPKey]
		if flagged != tc.bad || (!tc.bad && len(fields) > 0) {
			t.Errorf("%s=%v：错误字段 %v，期望拒绝=%v", ListenIPKey, tc.value, fields, tc.bad)
		}
	}
	// 严格解码的协议（fless、fraw 由节点端严格校验，面板这边由各自的内核校验器严格解码）同样放行
	raw, _ := json.Marshal(map[string]any{"cipher": "aes-256-gcm", ListenIPKey: "203.0.113.9", "no_such_key": 1})
	if _, fields := Validate("shadowsocks", 8388, raw); fields["protocol_config."+ListenIPKey] != "" || len(fields) == 0 {
		t.Fatalf("listen_ip 不该被报错，未知键照旧要报：%v", fields)
	}
}

// listen_ip 原样进配置文档顶层（节点端编排层读）。
func TestListenIPKernelConfigPassThrough(t *testing.T) {
	for _, nodeType := range []string{"vless", "shadowsocks", "hysteria2", "mieru"} {
		doc := KernelConfig(nodeType, map[string]any{ListenIPKey: "203.0.113.9"})
		if doc[ListenIPKey] != "203.0.113.9" {
			t.Errorf("%s 的配置文档应原样带 %s：%v", nodeType, ListenIPKey, doc)
		}
	}
}
