package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// invalidMsg 取校验错误里 outbounds 字段的原因。
func invalidMsg(err error) string {
	if e := errs.As(err); e != nil && e.Fields != nil {
		return e.Fields["outbounds"]
	}
	return ""
}

func groupInput(outs ...RoutingOutbound) RoutingInput {
	return RoutingInput{Outbounds: outs}
}

func TestValidateGroupSettings(t *testing.T) {
	cases := []struct {
		name, settings, want string
	}{
		{"缺成员", `{}`, "1 到 16 个成员"},
		{"多余的键", `{"members":["a"],"timeout":3}`, "只认"},
		{"拦截当成员", `{"members":["Block"]}`, "不能是「拦截」"},
		{"自己当成员", `{"members":["g"]}`, "不能把自己"},
		{"重复成员", `{"members":["a"," a "]}`, "重复"},
		{"策略不支持", `{"members":["a"],"strategy":"random"}`, "策略"},
		{"https 检查地址", `{"members":["a"],"probe_url":"https://x.example/"}`, "检查地址"},
		{"检查地址带账号", `{"members":["a"],"probe_url":"http://u:p@x.example/"}`, "检查地址"},
		{"检查端口 0", `{"members":["a"],"probe_url":"http://x.example:0/"}`, "检查地址"},
		{"检查间隔太短", `{"members":["a"],"probe_interval_s":4}`, "检查间隔"},
		{"检查间隔非整数", `{"members":["a"],"probe_interval_s":7.5}`, "只认"},
	}
	for _, c := range cases {
		_, _, err := validateGroupSettings("g", json.RawMessage(c.settings))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: err = %v，应含 %q", c.name, err, c.want)
		}
	}
	out, members, err := validateGroupSettings("g", json.RawMessage(`{"members":[" hk ","DIRECT"],"strategy":"HASH","probe_url":"http://x.example:8080/gen?a=1","probe_interval_s":10}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(members, ",") != "hk,direct" {
		t.Fatalf("成员没规范化：%v", members)
	}
	if string(out) != `{"members":["hk","direct"],"strategy":"hash","probe_url":"http://x.example:8080/gen?a=1","probe_interval_s":10}` {
		t.Fatalf("规范化结果：%s", out)
	}
}

func TestGroupRoutingRefs(t *testing.T) {
	socks := RoutingOutbound{Tag: "hk", Type: "socks", Settings: json.RawMessage(`{"server":"a.example","server_port":1080}`)}
	ok := groupInput(socks, RoutingOutbound{Tag: "best", Type: "GROUP", Settings: json.RawMessage(`{"members":["hk","jp","direct"]}`)})
	tags, err := validateRoutingInput(&ok)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRoutingRefs(&ok, tags); !strings.Contains(invalidMsg(err), "jp 不存在") {
		t.Fatalf("成员 jp 不在可见出站里应拒绝，err = %v", err)
	}
	if err := checkRoutingRefs(&ok, tags, map[string]bool{"jp": true}); err != nil {
		t.Fatalf("jp 在上层可见时应通过：%v", err)
	}
	nested := groupInput(socks,
		RoutingOutbound{Tag: "g1", Type: "group", Settings: json.RawMessage(`{"members":["hk"]}`)},
		RoutingOutbound{Tag: "g2", Type: "group", Settings: json.RawMessage(`{"members":["g1"]}`)})
	tags, err = validateRoutingInput(&nested)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRoutingRefs(&nested, tags); !strings.Contains(invalidMsg(err), "不能嵌套") {
		t.Fatalf("组嵌套应拒绝，err = %v", err)
	}
}

func TestDocGroupState(t *testing.T) {
	cases := []struct {
		doc         string
		uses, valid bool
	}{
		{`{"outbounds":[{"tag":"hk","type":"socks","settings":{}}]}`, false, true},
		{`{"outbounds":[{"tag":"hk","type":"socks","settings":{}},{"tag":"g","type":"group","settings":{"members":["hk","direct"]}}]}`, true, true},
		// 合并后成员被上层同名的组或拦截覆盖、或干脆不存在：节点端会整份拒收
		{`{"outbounds":[{"tag":"hk","type":"group","settings":{"members":["direct"]}},{"tag":"g","type":"group","settings":{"members":["hk"]}}]}`, true, false},
		{`{"outbounds":[{"tag":"g","type":"group","settings":{"members":["block"]}}]}`, true, false},
		{`{"outbounds":[{"tag":"g","type":"group","settings":{"members":["gone"]}}]}`, true, false},
	}
	for i, c := range cases {
		if uses, valid := docGroupState([]byte(c.doc)); uses != c.uses || valid != c.valid {
			t.Fatalf("第 %d 个：uses=%v valid=%v，应 %v %v", i+1, uses, valid, c.uses, c.valid)
		}
	}
}
