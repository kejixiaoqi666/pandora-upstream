package service

import (
	"encoding/json"
	"strings"
	"testing"
)

// 源 IP 的取值口径与节点端 outbound.SendThrough、前端 sendThroughProblem 一致。
func TestNormalizeSendThrough(t *testing.T) {
	bad := []struct {
		name, typ, settings, want string
	}{
		{"拦截不能带", "block", `{"send_through":"192.0.2.10"}`, "不能设源 IP"},
		{"组不能带", "group", `{"members":["a"],"send_through":"192.0.2.10"}`, "不能设源 IP"},
		{"不是字符串", "direct", `{"send_through":5}`, "要填 IP 地址"},
		{"域名", "direct", `{"send_through":"node.example.test"}`, "IPv4 或 IPv6"},
		{"带端口", "socks", `{"send_through":"192.0.2.10:443"}`, "IPv4 或 IPv6"},
		{"带 zone", "direct", `{"send_through":"fe80::1%eth0"}`, "IPv4 或 IPv6"},
		{"前导零", "direct", `{"send_through":"192.0.2.010"}`, "IPv4 或 IPv6"},
		{"IPv4 通配", "direct", `{"send_through":"0.0.0.0"}`, "通配或组播"},
		{"IPv6 通配", "http", `{"send_through":"::"}`, "通配或组播"},
		{"映射的通配", "direct", `{"send_through":"::ffff:0.0.0.0"}`, "通配或组播"},
		{"组播", "shadowsocks", `{"send_through":"224.0.0.1"}`, "通配或组播"},
		{"IPv6 组播", "direct", `{"send_through":"ff02::1"}`, "通配或组播"},
	}
	for _, c := range bad {
		if _, err := normalizeSendThrough("o", c.typ, json.RawMessage(c.settings)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：err = %v，应含 %q", c.name, err, c.want)
		}
	}

	good := []struct {
		typ, settings, want string
	}{
		{"direct", `{"send_through":" 192.0.2.10 "}`, `{"send_through":"192.0.2.10"}`},
		{"direct", `{"send_through":"::ffff:192.0.2.1"}`, `{"send_through":"192.0.2.1"}`},
		{"socks", `{"send_through":"2001:DB8::10","server":"a.example","server_port":1080}`, `{"send_through":"2001:db8::10","server":"a.example","server_port":1080}`},
		{"direct", `{"send_through":""}`, `{}`},
		// 没带这个键时原样返回，不重新序列化（拦截、组也一样）
		{"group", `{"members":["a"]}`, `{"members":["a"]}`},
		{"block", `{}`, `{}`},
	}
	for _, c := range good {
		out, err := normalizeSendThrough("o", c.typ, json.RawMessage(c.settings))
		if err != nil {
			t.Fatalf("%s %s：%v", c.typ, c.settings, err)
		}
		if string(out) != c.want {
			t.Fatalf("%s %s：得到 %s，应 %s", c.typ, c.settings, out, c.want)
		}
	}
}

// 保存路由时规范化写回，非法值按 outbounds 字段拒收。
func TestValidateRoutingInputSendThrough(t *testing.T) {
	in := groupInput(
		RoutingOutbound{Tag: "ip-b", Type: "direct", Settings: json.RawMessage(`{"send_through":" 2001:DB8::20 "}`)},
		RoutingOutbound{Tag: "hk", Type: "socks", Settings: json.RawMessage(`{"server":"a.example","server_port":1080,"send_through":"192.0.2.10"}`)},
	)
	if _, err := validateRoutingInput(&in); err != nil {
		t.Fatal(err)
	}
	if got := string(in.Outbounds[0].Settings); got != `{"send_through":"2001:db8::20"}` {
		t.Fatalf("直连的源 IP 没规范化：%s", got)
	}
	bad := groupInput(RoutingOutbound{Tag: "ip-b", Type: "direct", Settings: json.RawMessage(`{"send_through":"0.0.0.0"}`)})
	if _, err := validateRoutingInput(&bad); !strings.Contains(invalidMsg(err), "通配或组播") {
		t.Fatalf("通配源 IP 应拒收，err = %v", err)
	}
}

func TestDocUsesListenIP(t *testing.T) {
	for doc, want := range map[string]bool{
		`{"listen_ip":"192.0.2.10","server_port":443}`: true,
		`{"listen_ip":"","server_port":443}`:           false,
		`{"server_port":443}`:                          false,
		`not json`:                                     false,
	} {
		if got := docUsesListenIP([]byte(doc)); got != want {
			t.Fatalf("%s：得到 %v，应 %v", doc, got, want)
		}
	}
}

func TestDocUsesSendThrough(t *testing.T) {
	cases := []struct {
		doc  string
		uses bool
	}{
		{`{"outbounds":[{"tag":"hk","type":"socks","settings":{"server":"a.example"}}]}`, false},
		{`{"outbounds":[{"tag":"ip-b","type":"direct","settings":{"send_through":"192.0.2.10"}}]}`, true},
		{`{"outbounds":[{"tag":"hk","type":"shadowsocks","settings":{"send_through":"192.0.2.10"}}]}`, true},
		{`{}`, false},
		{`not json`, false},
	}
	for i, c := range cases {
		if got := docUsesSendThrough([]byte(c.doc)); got != c.uses {
			t.Fatalf("第 %d 个：得到 %v，应 %v", i+1, got, c.uses)
		}
	}
}
