package service

import "testing"

func TestPlanNameTraffic(t *testing.T) {
	cases := []struct {
		name string
		gib  float64
		ok   bool
	}{
		{"200G月付", 200, true},
		{"标准 100GB / 月", 100, true},
		{"大流量 1T", 1024, true},
		{"1.5TB 年付", 1536, true},
		{"50gib 入门", 50, true},
		{"200G 月付（200G）", 200, true}, // 同一个数写两次照样算
		{"100G 加 50G", 0, false},     // 两个不同的数不判
		{"不限量", 0, false},
		{"5Gbps 专线", 0, false}, // 后面紧跟字母，不是流量
		{"4G 手机卡套餐", 4, true},  // 已知的误判来源：只报警，人工看一眼
		{"0G 试用", 0, false},
		{"100G/50G", 0, false},
	}
	for _, c := range cases {
		gib, ok := planNameTraffic(c.name)
		if ok != c.ok || gib.binary != c.gib*(1<<30) {
			t.Errorf("%q：得到 %v %v，期望 %v %v", c.name, gib, ok, c.gib, c.ok)
		}
	}
}

func TestTrafficMatchesName(t *testing.T) {
	p := func(v int64) *int64 { return &v }
	if !trafficMatchesName(p(200<<30), namedTraffic{200 * (1 << 30), 200e9}) || !trafficMatchesName(p(200e9), namedTraffic{200 * (1 << 30), 200e9}) {
		t.Fatal("1024³ 与 10⁹ 两种换算都应算对")
	}
	if trafficMatchesName(p(100<<30), namedTraffic{200 * (1 << 30), 200e9}) || trafficMatchesName(nil, namedTraffic{200 * (1 << 30), 200e9}) {
		t.Fatal("额度不同或不限流量都应算不符")
	}
}

func TestTrafficDecimalTerabyte(t *testing.T) {
	n, ok := planNameTraffic("1TB")
	decimal, binary, wrong := int64(1e12), int64(1<<40), int64(1024e9)
	if !ok || !trafficMatchesName(&decimal, n) || !trafficMatchesName(&binary, n) || trafficMatchesName(&wrong, n) {
		t.Fatal("TB 的二进制和十进制量纲错误")
	}
}
