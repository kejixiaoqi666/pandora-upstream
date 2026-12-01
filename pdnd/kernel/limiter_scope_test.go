package kernel

import (
	"encoding/json"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

func TestTagScope(t *testing.T) {
	cases := map[string]string{
		"":                             "",
		"plain-tag":                    "",
		"abcd1234/node-1":              "abcd1234/",
		"ABCD1234/node-1":              "",
		"abcd123/node-1":               "",
		"abcd12345/node-1":             "",
		"abcd1234/a/b":                 "abcd1234/",
		core.TagScopePrefix("x") + "t": core.TagScopePrefix("x"),
	}
	for tag, want := range cases {
		if got := tagScope(tag); got != want {
			t.Errorf("tagScope(%q)=%q want %q", tag, got, want)
		}
	}
}

// 同一面板的两个入站共用一个限速桶；不同面板（用户 ID 可能重复）各有各的。
func TestNativeCoreSharesLimitersPerPanel(t *testing.T) {
	c := &NativeCore{}
	mk := func(tag string) *ss2022Adapter {
		a := &ss2022Adapter{}
		c.shareLimiters(a, &core.InboundConfig{Tag: tag})
		return a
	}
	p1, p2 := core.TagScopePrefix("panel-a"), core.TagScopePrefix("panel-b")
	a1, a2, b1 := mk(p1+"in1"), mk(p1+"in2"), mk(p2+"in1")
	u := core.User{ID: 5, SpeedLimit: 1000}
	if a1.limiters.For(u) == nil || a1.limiters.For(u) != a2.limiters.For(u) {
		t.Fatal("同一面板两个入站应共用一个桶")
	}
	if a1.limiters.For(u) == b1.limiters.For(u) {
		t.Fatal("不同面板同 ID 用户不能共用桶")
	}
}

func TestNodeSpeedCapKbps(t *testing.T) {
	mk := func(v any) *core.InboundConfig {
		return &core.InboundConfig{Raw: map[string]any{"speed_limit_kbps": v}}
	}
	cases := []struct {
		cfg  *core.InboundConfig
		want int
	}{
		{nil, 0},
		{&core.InboundConfig{}, 0},
		{mk(float64(2000)), 2000},
		{mk(300), 300},
		{mk(float64(0)), 0},
		{mk(float64(-5)), 0},
		{mk(float64(20_000_000)), 0},
		{mk(float64(2.5)), 0},
		{mk("100"), 0},
		// gRPC 下发的配置按 UseNumber 解码（node/server_config.go），数字是 json.Number
		{mk(json.Number("8000")), 8000},
		{mk(json.Number("2.5")), 0},
		{mk(json.Number("0")), 0},
		{mk(json.Number("10000001")), 0},
	}
	for i, c := range cases {
		if got := nodeSpeedCapKbps(c.cfg); got != c.want {
			t.Errorf("用例 %d：得到 %d，期望 %d", i, got, c.want)
		}
	}
}
