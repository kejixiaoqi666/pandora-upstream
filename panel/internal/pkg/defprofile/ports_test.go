package defprofile

import "testing"

func withPorts(pairs, same, seq int64) []Hour {
	h := hr(1, "a", ScenarioTLSGarbage, 100)
	h.PortPairs, h.PortSame, h.PortSeq = pairs, same, seq
	return []Hour{h}
}

// 源端口规律的门槛：样本数、比例、固定与顺序互斥，边界两侧各一例。
func TestPortPatternThresholds(t *testing.T) {
	type c struct {
		name               string
		pairs, same, seq   int64
		wantFixed, wantSeq bool
	}
	cases := []c{
		{"没有采样（旧节点）", 0, 0, 0, false, false},
		{"固定端口样本 7 对不够", 7, 7, 0, false, false},
		{"固定端口样本 8 对够", 8, 8, 0, true, false},
		{"固定 79%", 100, 79, 0, false, false},
		{"固定 80%", 100, 80, 0, true, false},
		{"固定 80% 时顺序不再叠加", 100, 80, 20, true, false},
		{"顺序样本 19 对不够", 19, 0, 19, false, false},
		{"顺序样本 20 对够", 20, 0, 20, false, true},
		{"顺序 79%", 100, 0, 79, false, false},
		{"顺序 80%", 100, 0, 80, false, true},
		{"固定不足 80% 但顺序够，算顺序", 100, 10, 80, false, true},
		{"随机端口", 100, 0, 1, false, false},
		{"混杂：固定 40%、顺序 40%", 100, 40, 40, false, false},
	}
	for _, tc := range cases {
		got := codes(Profile(Input{Hours: withPorts(tc.pairs, tc.same, tc.seq), PanelAccounts: NoPanelData}))
		_, fixed := got["port_fixed"]
		_, seq := got["port_sequential"]
		if fixed != tc.wantFixed || seq != tc.wantSeq {
			t.Errorf("%s：fixed=%v seq=%v，期望 %v %v", tc.name, fixed, seq, tc.wantFixed, tc.wantSeq)
		}
		if fixed && got["port_fixed"] != 15 || seq && got["port_sequential"] != 8 {
			t.Errorf("%s：分值不对 %v", tc.name, got)
		}
	}
}

// 端口摘要跨小时、跨服务器累加；负数（库里不会有）不会把别处的样本抵消掉。
func TestPortFeaturesAccumulate(t *testing.T) {
	a := hr(1, "a", ScenarioTLSGarbage, 10)
	a.PortPairs, a.PortSame = 5, 5
	b := hr(2, "b", ScenarioTLSGarbage, 10)
	b.PortPairs, b.PortSame = 4, 4
	c := hr(4, "a", ScenarioTLSGarbage, 10)
	c.PortPairs, c.PortSeq = 6, 6
	d := hr(5, "b", ScenarioTLSGarbage, 10)
	d.PortPairs, d.PortSeq = 3, 3
	neg := hr(6, "a", ScenarioAuthFail, 10)
	neg.PortPairs, neg.PortSame, neg.PortSeq = -50, -50, -50
	f := Extract([]Hour{a, b, c, d, neg})
	if f.PortPairs != 18 || f.PortSame != 9 || f.PortSeq != 9 {
		t.Fatalf("累加不对：%+v", f)
	}
	if got := codes(Profile(Input{Hours: []Hour{a, b}, PanelAccounts: NoPanelData})); got["port_fixed"] != 15 {
		t.Fatalf("两小时各不到门槛但合起来够：%v", got)
	}
}

// 常见扫描器与普通客户端的样本向量。
func TestPortPatternVectors(t *testing.T) {
	vectors := []struct {
		name             string
		pairs, same, seq int64
		want             string
	}{
		{"masscan 式：整轮同一个固定源端口", 400, 399, 0, "port_fixed"},
		{"zmap 式：同一目标的探测源端口相同或逐次加一", 120, 100, 20, "port_fixed"},
		{"逐个连接的扫描器：系统临时端口顺序递增", 300, 0, 290, "port_sequential"},
		{"普通客户端：每次连接换随机临时端口", 300, 0, 0, ""},
		{"普通客户端重连几次", 5, 0, 5, ""},
		{"共享出口（大量用户交错使用端口）", 300, 2, 3, ""},
	}
	for _, v := range vectors {
		got := codes(Profile(Input{Hours: withPorts(v.pairs, v.same, v.seq), PanelAccounts: NoPanelData}))
		for _, code := range []string{"port_fixed", "port_sequential"} {
			_, has := got[code]
			if has != (code == v.want) {
				t.Errorf("%s：%s 有=%v，期望命中 %q", v.name, code, has, v.want)
			}
		}
	}
}

// 端口规律只是佐证：单独一项不会把没有其他异常的来源推过观察档，且认证成功的来源照样被扣分。
func TestPortPatternIsCorroborationOnly(t *testing.T) {
	r := Profile(Input{Hours: withPorts(400, 400, 0), PanelAccounts: NoPanelData})
	if r.Score >= 40 {
		t.Fatalf("端口规律加上一项普通探测不该到 elevated：%d %+v", r.Score, r.Evidence)
	}
	h := withPorts(400, 400, 0)
	h[0].Authenticated = true
	r2 := Profile(Input{Hours: h, PanelAccounts: NoPanelData})
	if r2.Score >= r.Score {
		t.Fatalf("认证成功过应降分：%d >= %d", r2.Score, r.Score)
	}
}
