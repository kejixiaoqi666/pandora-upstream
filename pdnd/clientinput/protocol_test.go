package clientinput

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestProtocolExtensionEquivalent(t *testing.T) {
	for _, typ := range []string{"fless", "fraw"} {
		settings := `{"endpoint":"https://signal.example.test","user":"public-user","password":"public credential","candidate_ips":["192.0.2.1"],"mode":"datachannel","wire_version":1}`
		if typ == "fless" {
			settings = `{"server":"node.example.test","server_port":443,"password":"public credential","server_name":"node.example.test","public_key":"CQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","short_id":"01020304","wire_version":1,"carrier":"direct"}`
		}
		var want Node
		for _, format := range []string{"mihomo", "clash-meta", "sing-box"} {
			name := "name"
			if format == "sing-box" {
				name = "tag"
			}
			wire := `{"` + name + `":"fixture","type":"` + typ + `","pandora":{"version":1,"settings":` + settings + `}}`
			n, err := Decode(format, strings.NewReader(wire))
			if err != nil {
				t.Fatal(typ, format, err)
			}
			if want.Name == "" {
				want = n
			}
			if !reflect.DeepEqual(n, want) {
				t.Fatal("同一协议的格式转换结果不一致")
			}
			encoded, err := json.Marshal(n)
			if err != nil || !strings.Contains(string(encoded), `"settings":{`) {
				t.Fatal("中立节点settings不是JSON对象", err)
			}
			for _, bad := range []string{
				strings.Replace(wire, `"version":1`, `"version":2`, 1),
				strings.Replace(wire, `"wire_version":1`, `"wire_version":2`, 1),
				strings.Replace(wire, `"settings":{`, `"settings":{"insecure":true,`, 1),
				strings.Replace(wire, `"settings":{`, `"settings":{"wire_version":1,`, 1),
				strings.Replace(wire, `"pandora":{`, `"server":"ignored.example.test","pandora":{`, 1),
				strings.Replace(wire, `"settings":`+settings, `"settings":null`, 1),
				strings.Replace(wire, `"password":"public credential"`, `"password":null`, 1),
				strings.Replace(wire, `"wire_version":1`, `"wire_version":1.5`, 1),
			} {
				if _, err := Decode(format, strings.NewReader(bad)); err == nil {
					t.Fatal("非法扩展被接受：", typ, format)
				}
			}
		}
	}
}

func TestProtocolYAMLExtensionAndNestedNull(t *testing.T) {
	wire := "name: fixture\ntype: fless\npandora:\n  version: 1\n  settings:\n    server: node.example.test\n    server_port: 443\n    password: public-fixture\n    server_name: node.example.test\n    public_key: CQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n    short_id: '01020304'\n    wire_version: 1\n    carrier: direct\n"
	if _, err := Decode("mihomo", strings.NewReader(wire)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(wire, "443", "443.5", 1),
		wire + "    fragment: null\n",
		wire + "    server: other.example.test\n",
		wire + "    downlink: null\n",
		wire + "---\nname: other\n",
	} {
		if _, err := Decode("mihomo", strings.NewReader(bad)); err == nil {
			t.Fatal("非法YAML协议字段被接受")
		}
	}
}
