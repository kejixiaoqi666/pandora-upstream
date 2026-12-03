package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func flessForm(extra string) json.RawMessage {
	return json.RawMessage(`{"network":"tcp","carrier":"webdav","reality_settings":{"dest":"www.example.com:443","server_name":"www.example.com",` +
		`"private_key":"` + parityRealityPri + `","public_key":"` + parityRealityPub + `","short_id":"0a1b2c3d"}` + extra + `}`)
}

func TestValidateHY3(t *testing.T) {
	base := `{"network":"udp","cert_mode":"self"`
	cases := []struct {
		name, nodeType, cfg, field string
	}{
		{"turbo", "hy3", base + `,"hy3_mode":"turbo"}`, ""},
		{"masque", "hy3", base + `,"hy3_mode":"masque"}`, ""},
		{"masque 配混淆", "hy3", base + `,"hy3_mode":"masque","obfs":{"type":"salamander","password":"pw"}}`, "protocol_config.hy3_mode"},
		{"未知模式", "hy3", base + `,"hy3_mode":"fast"}`, "protocol_config.hy3_mode"},
		{"hysteria2 不收", "hysteria2", base + `,"hy3_mode":"turbo"}`, "protocol_config.hy3_mode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, fields := Validate(tc.nodeType, 8443, json.RawMessage(tc.cfg))
			if tc.field == "" && len(fields) != 0 {
				t.Fatalf("合法配置被拒：%v", fields)
			}
			if tc.field != "" && fields[tc.field] == "" {
				t.Fatalf("应报 %s，实际 %v", tc.field, fields)
			}
		})
	}
	if l4 := ListenL4("hy3", json.RawMessage(base+`,"hy3_caps":"tcp-fallback"}`)); l4 != ListenTCPUDP {
		t.Fatalf("hy3 tcp-fallback 的 L4 = %s", l4)
	}
}

func TestValidateFless(t *testing.T) {
	cases := []struct {
		name  string
		port  int
		cfg   json.RawMessage
		field string
	}{
		{"standard", 443, flessForm(""), ""},
		{"非 443", 8443, flessForm(""), "server_port"},
		{"未知外壳", 443, json.RawMessage(strings.Replace(string(flessForm("")), `"webdav"`, `"smtp"`, 1)), "protocol_config.carrier"},
		{"非对称", 443, flessForm(`,"topology":"asymmetric","additional_listeners":[{"listen":"203.0.113.9","carrier":"direct"}]`), ""},
		{"非对称缺入口", 443, flessForm(`,"topology":"asymmetric"`), "protocol_config.additional_listeners"},
		{"标准带入口", 443, flessForm(`,"additional_listeners":[{"listen":"203.0.113.9","carrier":"direct"}]`), "protocol_config.additional_listeners"},
		{"入口内网", 443, flessForm(`,"topology":"asymmetric","additional_listeners":[{"listen":"10.0.0.2","carrier":"direct"}]`), "protocol_config.additional_listeners"},
		{"入口重复", 443, flessForm(`,"topology":"asymmetric","additional_listeners":[{"listen":"203.0.113.9","carrier":"direct"},{"listen":"203.0.113.9","carrier":"webdav"}]`), "protocol_config.additional_listeners"},
		{"入口夹带私钥", 443, flessForm(`,"topology":"asymmetric","additional_listeners":[{"listen":"203.0.113.9","carrier":"direct","private_key":"x"}]`), "protocol_config.additional_listeners"},
		{"未知字段", 443, flessForm(`,"relay":{}`), "protocol_config"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, fields := Validate("fless", tc.port, tc.cfg)
			if tc.field == "" && len(fields) != 0 {
				t.Fatalf("合法配置被拒：%v", fields)
			}
			if tc.field != "" {
				found := false
				for k := range fields {
					found = found || strings.HasPrefix(k, tc.field)
				}
				if !found {
					t.Fatalf("应报 %s，实际 %v", tc.field, fields)
				}
			}
		})
	}

	var stored map[string]any
	if err := json.Unmarshal(flessForm(`,"topology":"asymmetric","additional_listeners":[{"listen":"203.0.113.9","carrier":"direct"}]`), &stored); err != nil {
		t.Fatal(err)
	}
	doc := KernelConfig("fless", stored)
	if doc["security"] != "reality" || doc["wire_version"] != 1 || doc["public_key"] != parityRealityPub {
		t.Fatalf("翻译缺固定字段：%v", doc)
	}
	listener := doc["additional_listeners"].([]any)[0].(map[string]any)
	if listener["private_key"] != parityRealityPri || listener["dest"] != "www.example.com:443" || listener["listen"] != "203.0.113.9" {
		t.Fatalf("附加入口没补齐主入口 REALITY 参数：%v", listener)
	}
	StripSubscriptionOnly("fless", doc)
	if _, has := doc["public_key"]; has {
		t.Fatal("public_key 不应进节点配置")
	}
}

func TestValidateFraw(t *testing.T) {
	good := `{"network":"tcp","mode":"datachannel","cert_mode":"self","candidate_ips":"203.0.113.10","tls_settings":{"server_name":"node.example.com"}}`
	cases := []struct {
		name, cfg, field string
	}{
		{"合法", good, ""},
		{"多个候选", strings.Replace(good, `"203.0.113.10"`, `["203.0.113.10","2001:db8::1"]`, 1), ""},
		{"缺候选", strings.Replace(good, `"candidate_ips":"203.0.113.10",`, ``, 1), "protocol_config.candidate_ips"},
		{"回环候选", strings.Replace(good, `"203.0.113.10"`, `"127.0.0.1"`, 1), "protocol_config.candidate_ips"},
		{"重复候选", strings.Replace(good, `"203.0.113.10"`, `["203.0.113.10","203.0.113.10"]`, 1), "protocol_config.candidate_ips"},
		{"媒体模式", strings.Replace(good, `"datachannel"`, `"media"`, 1), ""},
		{"未知模式", strings.Replace(good, `"datachannel"`, `"srtp"`, 1), "protocol_config.mode"},
		{"手填缺路径", strings.Replace(good, `"self"`, `"file"`, 1), "protocol_config.cert_path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, fields := Validate("fraw", 8443, json.RawMessage(tc.cfg))
			if tc.field == "" && len(fields) != 0 {
				t.Fatalf("合法配置被拒：%v", fields)
			}
			if tc.field != "" && fields[tc.field] == "" {
				t.Fatalf("应报 %s，实际 %v", tc.field, fields)
			}
		})
	}
	var stored map[string]any
	if err := json.Unmarshal([]byte(good), &stored); err != nil {
		t.Fatal(err)
	}
	doc := KernelConfig("fraw", stored)
	if doc["wire_version"] != 1 || doc["tls"] != true || doc["server_name"] != "node.example.com" {
		t.Fatalf("翻译缺固定字段：%v", doc)
	}
	if ips, ok := doc["candidate_ips"].([]string); !ok || len(ips) != 1 {
		t.Fatalf("候选 IP 应翻成数组：%v", doc["candidate_ips"])
	}
	StripSubscriptionOnly("fraw", doc)
	for _, k := range []string{"candidate_ips", "server_name"} {
		if _, has := doc[k]; has {
			t.Fatalf("%s 不应进节点配置", k)
		}
	}
	if l4 := ListenL4("fraw", json.RawMessage(good)); l4 != ListenTCP {
		t.Fatalf("fraw 的 L4 = %s", l4)
	}
}

// FlessScope 是两端（配置文档与订阅）共用的派生值，钉住一组向量防止悄悄改算法。
func TestFlessScopeVector(t *testing.T) {
	var id [16]byte
	for i := range id {
		id[i] = byte(i)
	}
	got := FlessScope(id)
	// hex(SHA256("pandora/fless/scope/v1\x00" || 00 01 … 0f)[:16])，用独立实现（Node crypto）算出
	if got != "1dbfbc3726ccdd32c38a670db401febc" {
		t.Fatalf("scope 向量变了：%s", got)
	}
	id[0] = 1
	if FlessScope(id) == got {
		t.Fatal("不同节点的 scope 相同")
	}
}

// wantSchemaStatus 是每个协议该有的状态：自研的三个标 experimental，其余 stable。
func wantSchemaStatus(nodeType string) string {
	switch nodeType {
	case "hy3", "fless", "fraw":
		return "experimental"
	}
	return "stable"
}

// 自研的三个协议标成实验：后台新建节点的协议列表只列 stable，所以缺省不显示；
// 面板一侧照常保存与校验（上面的 Validate 用例）。派生自 hysteria2 的 hy3 不能把 hysteria2 也带成实验。
func TestSelfDevelopedProtocolsAreExperimental(t *testing.T) {
	var experimental []string
	for _, s := range Schemas() {
		if s.Status != wantSchemaStatus(s.NodeType) {
			t.Errorf("%s status=%q，期望 %q", s.NodeType, s.Status, wantSchemaStatus(s.NodeType))
		}
		if s.Status == "experimental" {
			experimental = append(experimental, s.NodeType)
		}
	}
	if got := strings.Join(experimental, ","); got != "fless,fraw,hy3" {
		t.Fatalf("实验协议 = %s，期望 fless,fraw,hy3", got)
	}
}
