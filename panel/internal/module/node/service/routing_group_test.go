package service

import (
	"encoding/json"
	"strings"
	"testing"
)

func groupOut(tag, settings string) RoutingOutbound {
	return RoutingOutbound{Tag: tag, Type: "group", Settings: json.RawMessage(settings)}
}

func relayOut(tag string) RoutingOutbound {
	return RoutingOutbound{Tag: tag, Type: "socks", Settings: json.RawMessage(`{"server":"192.0.2.1","server_port":1080}`)}
}

// 出站组 settings 的保存校验：口径与节点端 parseGroup 一致（键白名单、1–16 个成员、策略、检查地址只收 http 与公网 IP、间隔 5–600 秒），
// 面板另拒 block、自己、重复成员；规范化后成员标签按内建出站小写、策略小写。
func TestValidateGroupSettings(t *testing.T) {
	members17 := `"m0"`
	for i := 1; i < 17; i++ {
		members17 += `,"m` + string(rune('a'+i)) + `"`
	}
	for _, tc := range []struct {
		name, settings string
		bad            bool
	}{
		{"最简", `{"members":["r1"]}`, false},
		{"全键", `{"members":["r1","DIRECT"],"strategy":"HASH","probe_url":"http://example.com/generate_204","probe_interval_s":600}`, false},
		{"检查地址公网 IP", `{"members":["r1"],"probe_url":"http://203.0.113.9:8080/x"}`, false},
		{"没有成员", `{"members":[]}`, true},
		{"17 个成员", `{"members":[` + members17 + `]}`, true},
		{"未知键", `{"members":["r1"],"tolerance":3}`, true},
		{"成员是 block", `{"members":["r1","Block"]}`, true},
		{"成员是自己", `{"members":["g"]}`, true},
		{"成员重复", `{"members":["r1","r1"]}`, true},
		{"策略不认", `{"members":["r1"],"strategy":"round_robin"}`, true},
		{"检查地址 https", `{"members":["r1"],"probe_url":"https://example.com/"}`, true},
		{"检查地址本机", `{"members":["r1"],"probe_url":"http://127.0.0.1/204"}`, true},
		{"检查地址内网", `{"members":["r1"],"probe_url":"http://10.0.0.1/204"}`, true},
		// 带 zone 的 IP 与节点端 parseProbeURL 同口径：去 zone 再判，非公网拒、公网收
		{"检查地址带 zone 的未指定", `{"members":["r1"],"probe_url":"http://[::%25lo]/"}`, true},
		{"检查地址带 zone 的 6to4 内网", `{"members":["r1"],"probe_url":"http://[2002:a00:1::%25eth0]/"}`, true},
		{"检查地址带 zone 的公网", `{"members":["r1"],"probe_url":"http://[2001:4860:4860::8888%25eth0]/204"}`, false},
		{"检查地址带账号", `{"members":["r1"],"probe_url":"http://u:p@example.com/"}`, true},
		{"检查地址 localhost", `{"members":["r1"],"probe_url":"http://localhost:8080/204"}`, true},
		{"检查地址 *.localhost（大写、末尾点）", `{"members":["r1"],"probe_url":"http://Probe.LOCALHOST./204"}`, true},
		{"检查地址 localhost 开头的域名不算", `{"members":["r1"],"probe_url":"http://localhost.example.com/204"}`, false},
		{"检查地址端口 0", `{"members":["r1"],"probe_url":"http://example.com:0/"}`, true},
		{"检查地址端口越界", `{"members":["r1"],"probe_url":"http://example.com:99999/"}`, true},
		{"检查地址端口不是数字", `{"members":["r1"],"probe_url":"http://example.com:abc/"}`, true},
		{"检查地址括号没配对", `{"members":["r1"],"probe_url":"http://["}`, true},
		{"检查地址过长", `{"members":["r1"],"probe_url":"http://example.com/` + strings.Repeat("a", maxGroupProbeURL) + `"}`, true},
		{"间隔太短", `{"members":["r1"],"probe_interval_s":4}`, true},
		{"间隔太长", `{"members":["r1"],"probe_interval_s":601}`, true},
	} {
		got, err := validateGroupSettings("g", json.RawMessage(tc.settings))
		if (err != nil) != tc.bad {
			t.Errorf("%s：err=%v，期望拒绝=%v", tc.name, err, tc.bad)
		}
		if tc.name == "全键" && string(got) != `{"members":["r1","direct"],"strategy":"hash","probe_url":"http://example.com/generate_204","probe_interval_s":600}` {
			t.Errorf("规范化结果 %s", got)
		}
	}
}

// 保存一个范围的出站：组走规范化，成员要在可见的出站里、不能是组；send_through 规范化（空值去键）、不合法 422，block 与组不能带。
func TestValidateRoutingInputGroupsAndSendThrough(t *testing.T) {
	ok := &RoutingInput{Outbounds: []RoutingOutbound{
		relayOut("r1"),
		{Tag: "d", Type: "direct", Settings: json.RawMessage(`{"send_through":" ::ffff:192.0.2.10 "}`)},
		{Tag: "r2", Type: "http", Settings: json.RawMessage(`{"server":"192.0.2.2","server_port":8080,"send_through":""}`)},
		groupOut("g", `{"members":["r1","d","direct"],"strategy":"Fallback"}`),
	}}
	tags, err := validateRoutingInput(ok)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRoutingRefs(ok, tags); err != nil {
		t.Fatal(err)
	}
	if got := string(ok.Outbounds[1].Settings); got != `{"send_through":"192.0.2.10"}` {
		t.Fatalf("send_through 应规范化：%s", got)
	}
	if strings.Contains(string(ok.Outbounds[2].Settings), "send_through") {
		t.Fatalf("空 send_through 应去掉键：%s", ok.Outbounds[2].Settings)
	}
	if got := string(ok.Outbounds[3].Settings); got != `{"members":["r1","d","direct"],"strategy":"fallback"}` {
		t.Fatalf("组 settings 应规范化：%s", got)
	}

	for _, tc := range []struct {
		name string
		outs []RoutingOutbound
	}{
		{"源 IP 通配", []RoutingOutbound{{Tag: "d", Type: "direct", Settings: json.RawMessage(`{"send_through":"0.0.0.0"}`)}}},
		{"源 IP 组播", []RoutingOutbound{{Tag: "d", Type: "socks", Settings: json.RawMessage(`{"send_through":"ff02::1"}`)}}},
		{"源 IP 带 zone", []RoutingOutbound{{Tag: "d", Type: "direct", Settings: json.RawMessage(`{"send_through":"fe80::1%eth0"}`)}}},
		{"源 IP 是 IPv6 链路本地", []RoutingOutbound{{Tag: "d", Type: "direct", Settings: json.RawMessage(`{"send_through":"fe80::1"}`)}}},
		{"源 IP 是域名", []RoutingOutbound{{Tag: "d", Type: "direct", Settings: json.RawMessage(`{"send_through":"example.com"}`)}}},
		{"源 IP 不是字符串", []RoutingOutbound{{Tag: "d", Type: "direct", Settings: json.RawMessage(`{"send_through":1}`)}}},
		{"拦截带源 IP", []RoutingOutbound{{Tag: "b", Type: "block", Settings: json.RawMessage(`{"send_through":"192.0.2.10"}`)}}},
		{"组带源 IP", []RoutingOutbound{relayOut("r1"), groupOut("g", `{"members":["r1"],"send_through":"192.0.2.10"}`)}},
	} {
		if _, err := validateRoutingInput(&RoutingInput{Outbounds: tc.outs}); fieldErr(err, "outbounds") == "" {
			t.Errorf("%s 应 422 outbounds，得 %v", tc.name, err)
		}
	}

	for _, tc := range []struct {
		name string
		outs []RoutingOutbound
		want string
	}{
		{"成员不存在", []RoutingOutbound{groupOut("g", `{"members":["nope"]}`)}, "不存在"},
		{"组嵌套", []RoutingOutbound{relayOut("r1"), groupOut("g1", `{"members":["r1"]}`), groupOut("g2", `{"members":["g1"]}`)}, "嵌套"},
		{"同一成员两组检查地址不同", []RoutingOutbound{relayOut("r1"), groupOut("g1", `{"members":["r1"]}`), groupOut("g2", `{"members":["direct","r1"],"probe_url":"http://example.com/204"}`)}, "检查地址不同"},
	} {
		in := &RoutingInput{Outbounds: tc.outs}
		tags, err := validateRoutingInput(in)
		if err != nil {
			t.Fatalf("%s：%v", tc.name, err)
		}
		if msg := fieldErr(checkRoutingRefs(in, tags), "outbounds"); !strings.Contains(msg, tc.want) {
			t.Errorf("%s：得 %q，应含 %q", tc.name, msg, tc.want)
		}
	}
	// 成员在别的范围（全局）里：可见即放行
	in := &RoutingInput{Outbounds: []RoutingOutbound{groupOut("g", `{"members":["global-relay"]}`)}}
	tags, _ = validateRoutingInput(in)
	if err := checkRoutingRefs(in, tags, map[string]bool{"global-relay": true}); err != nil {
		t.Fatalf("成员在可见的别的范围里应放行：%v", err)
	}
	// 一组留空、一组显式填缺省地址：节点端实际是同一个地址，不算不同（两种顺序都试）
	for _, pair := range [][2]string{{`{"members":["r1"]}`, `{"members":["r1"],"probe_url":"` + defaultGroupProbeURL + `"}`}, {`{"members":["r1"],"probe_url":"` + defaultGroupProbeURL + `"}`, `{"members":["r1"]}`}} {
		in := &RoutingInput{Outbounds: []RoutingOutbound{relayOut("r1"), groupOut("g1", pair[0]), groupOut("g2", pair[1])}}
		tags, err := validateRoutingInput(in)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkRoutingRefs(in, tags); err != nil {
			t.Errorf("留空与显式缺省地址应视为相同：%v", err)
		}
	}
}

// 合并后的文档里组成员要是普通出站：在别的范围被同名的组或 block 覆盖、或被删掉，下发前判为不可用。
func TestDocGroupState(t *testing.T) {
	for _, tc := range []struct {
		name, doc   string
		uses, valid bool
	}{
		{"没有分流", `{"server_port":443}`, false, true},
		{"没有组", `{"outbounds":[{"tag":"r1","type":"socks","settings":{}}]}`, false, true},
		{"组可用", `{"outbounds":[{"tag":"r1","type":"socks","settings":{}},{"tag":"g","type":"group","settings":{"members":["r1","direct"]}}]}`, true, true},
		{"成员不存在", `{"outbounds":[{"tag":"g","type":"group","settings":{"members":["r1"]}}]}`, true, false},
		{"成员被组覆盖", `{"outbounds":[{"tag":"r1","type":"group","settings":{"members":["direct"]}},{"tag":"g","type":"group","settings":{"members":["r1"]}}]}`, true, false},
		{"成员是 block", `{"outbounds":[{"tag":"x","type":"block","settings":{}},{"tag":"g","type":"group","settings":{"members":["x"]}}]}`, true, false},
		{"没有成员", `{"outbounds":[{"tag":"g","type":"group","settings":{}}]}`, true, false},
		{"同一成员两组检查地址相同", `{"outbounds":[{"tag":"r1","type":"socks","settings":{}},{"tag":"g1","type":"group","settings":{"members":["r1"]}},{"tag":"g2","type":"group","settings":{"members":["r1"]}}]}`, true, true},
		{"一组留空一组显式缺省地址（合并后）", `{"outbounds":[{"tag":"r1","type":"socks","settings":{}},{"tag":"g1","type":"group","settings":{"members":["r1"],"probe_url":"http://cp.cloudflare.com/generate_204"}},{"tag":"g2","type":"group","settings":{"members":["r1"]}}]}`, true, true},
		{"同一成员两组检查地址不同（合并后）", `{"outbounds":[{"tag":"r1","type":"socks","settings":{}},{"tag":"g1","type":"group","settings":{"members":["r1"]}},{"tag":"g2","type":"group","settings":{"members":["r1"],"probe_url":"http://example.com/204"}}]}`, true, false},
	} {
		uses, valid := docGroupState([]byte(tc.doc))
		if uses != tc.uses || valid != tc.valid {
			t.Errorf("%s：uses=%v valid=%v，期望 %v %v", tc.name, uses, valid, tc.uses, tc.valid)
		}
	}
	// 源 IP 只算用得到的出站：被规则、final 引用的，与被引用的组的成员；闲置出站带了不算（不然旧服务器上的节点全被跳过）
	for _, tc := range []struct {
		name, doc string
		uses      bool
	}{
		{"规则引用", `{"outbounds":[{"tag":"d","type":"direct","settings":{"send_through":"192.0.2.10"}}],"routes":[{"outbound":"d","matcher":{}}],"final":"direct"}`, true},
		{"final 引用", `{"outbounds":[{"tag":"d","type":"direct","settings":{"send_through":"192.0.2.10"}}],"final":"d"}`, true},
		{"被引用的组的成员", `{"outbounds":[{"tag":"d","type":"direct","settings":{"send_through":"192.0.2.10"}},{"tag":"g","type":"group","settings":{"members":["d"]}}],"routes":[{"outbound":"g","matcher":{}}],"final":"direct"}`, true},
		{"闲置出站", `{"outbounds":[{"tag":"d","type":"direct","settings":{"send_through":"192.0.2.10"}}],"routes":[],"final":"direct"}`, false},
		{"闲置组的成员", `{"outbounds":[{"tag":"d","type":"direct","settings":{"send_through":"192.0.2.10"}},{"tag":"g","type":"group","settings":{"members":["d"]}}],"final":"direct"}`, false},
		{"被引用但没带", `{"outbounds":[{"tag":"d","type":"direct","settings":{}}],"final":"d"}`, false},
	} {
		if got := docUsesSendThrough([]byte(tc.doc)); got != tc.uses {
			t.Errorf("docUsesSendThrough %s：得 %v", tc.name, got)
		}
	}
	if !docUsesListenIP([]byte(`{"listen_ip":"192.0.2.10"}`)) || docUsesListenIP([]byte(`{"listen_ip":""}`)) || docUsesListenIP([]byte(`{}`)) {
		t.Error("docUsesListenIP 判错")
	}
}
