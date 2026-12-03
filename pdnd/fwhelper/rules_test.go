package fwhelper

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// testNow 是所有测试的「现在」；deny 的到期时刻都写成相对它的秒数。
var testNow = time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)

func exp(sec int) int64 { return testNow.Unix() + int64(sec) }

func baseRules() Rules {
	return Rules{Version: Version, Seq: 7, Enabled: true, ServedPorts: []int{443, 8443}, Scan: DefaultScan(),
		NeverBlock: []string{"203.0.113.0/24"}, Deny: []Deny{{Prefix: "198.51.100.0/24", ExpiresUnix: exp(600)}}}
}

// 服务端口经过去重用的 map，编译结果必须排好序（渲染出的脚本与状态里的输入摘要都依赖稳定的顺序）；端口多，乱序几乎必然被发现。
func TestCompileServedPortsSortedAndDeduped(t *testing.T) {
	r := baseRules()
	r.ServedPorts = nil
	for i := 0; i < 300; i++ {
		r.ServedPorts = append(r.ServedPorts, 65000-i*7, 65000-i*7) // 降序且每个重复一次
	}
	c, err := r.Compile(testNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Served) != 300 {
		t.Fatalf("应去重成 300 个：%d", len(c.Served))
	}
	for i := 1; i < len(c.Served); i++ {
		if c.Served[i-1] >= c.Served[i] {
			t.Fatalf("应严格升序：%v", c.Served[:i+1])
		}
	}
}

func mustJSON(t *testing.T, r Rules) []byte {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestParseRejects(t *testing.T) {
	good := mustJSON(t, baseRules())
	cases := map[string][]byte{
		"空":          nil,
		"不是 JSON":    []byte("table inet x {}"),
		"未知字段":       []byte(strings.Replace(string(good), `"seq":7`, `"seq":7,"extra":"flush ruleset"`, 1)),
		"后面有多余内容":    append(append([]byte{}, good...), []byte(` {"version":1}`)...),
		"超大":         []byte(strings.Repeat(" ", MaxFileBytes+1)),
		"字段类型不对":     []byte(`{"version":"1"}`),
		"端口是字符串":     []byte(`{"version":1,"enabled":true,"served_ports":["443"]}`),
		"数组里夹 nft 句": []byte(`{"version":1,"enabled":true,"served_ports":[443],"never_block":["1.0.0.0/8; flush ruleset"]}`),
	}
	for name, data := range cases {
		r, err := Parse(data)
		if err == nil {
			// 类型都对的（数组里夹句子）要在 Compile 里拒绝
			if _, err = r.Compile(testNow); err == nil {
				t.Errorf("%s：应被拒绝", name)
				continue
			}
		}
		if !errors.Is(err, ErrBadRules) {
			t.Errorf("%s：错误应是 ErrBadRules：%v", name, err)
		}
	}
	if _, err := Parse(good); err != nil {
		t.Fatalf("合法文件被拒绝：%v", err)
	}
}

func TestCompileValidation(t *testing.T) {
	mod := func(f func(*Rules)) Rules {
		r := baseRules()
		f(&r)
		return r
	}
	cases := []struct {
		name string
		r    Rules
		ok   bool
	}{
		{"基线", baseRules(), true},
		{"版本不对", mod(func(r *Rules) { r.Version = 2 }), false},
		{"端口 0", mod(func(r *Rules) { r.ServedPorts = []int{0} }), false},
		{"端口 65536", mod(func(r *Rules) { r.ServedPorts = []int{65536} }), false},
		{"端口 65535", mod(func(r *Rules) { r.ServedPorts = []int{65535} }), true},
		{"端口 1", mod(func(r *Rules) { r.ServedPorts = []int{1} }), true},
		{"开了扫描判定却没有服务端口", mod(func(r *Rules) { r.ServedPorts = nil }), false},
		{"没有服务端口但没开扫描判定", mod(func(r *Rules) { r.ServedPorts = nil; r.Scan.Enabled = false }), true},
		{"快速速率 0", mod(func(r *Rules) { r.Scan.FastRate = 0 }), false},
		{"快速速率 10000", mod(func(r *Rules) { r.Scan.FastRate = 10000 }), true},
		{"快速速率 10001", mod(func(r *Rules) { r.Scan.FastRate = 10001 }), false},
		{"快速突发 0", mod(func(r *Rules) { r.Scan.FastBurst = 0 }), false},
		{"快速突发 10001", mod(func(r *Rules) { r.Scan.FastBurst = 10001 }), false},
		{"慢速 0", mod(func(r *Rules) { r.Scan.SlowPerMin = 0 }), false},
		{"慢速 100001", mod(func(r *Rules) { r.Scan.SlowPerMin = 100001 }), false},
		{"慢速突发 0", mod(func(r *Rules) { r.Scan.SlowBurst = 0 }), false},
		{"标记时长 59", mod(func(r *Rules) { r.Scan.TTLSec = 59 }), false},
		{"标记时长 60", mod(func(r *Rules) { r.Scan.TTLSec = 60 }), true},
		{"标记时长 86400", mod(func(r *Rules) { r.Scan.TTLSec = 86400 }), true},
		{"标记时长 86401", mod(func(r *Rules) { r.Scan.TTLSec = 86401 }), false},
		{"没开扫描判定时不查扫描参数", mod(func(r *Rules) { r.Scan = Scan{} }), true},
		{"前缀写不对", mod(func(r *Rules) { r.Deny[0].Prefix = "198.51.100.0" }), false},
		{"主机位不为 0", mod(func(r *Rules) { r.Deny[0].Prefix = "198.51.100.5/24" }), false},
		{"IPv4 /8 可以", mod(func(r *Rules) { r.Deny[0].Prefix = "10.0.0.0/8" }), true},
		{"IPv4 /7 太宽", mod(func(r *Rules) { r.Deny[0].Prefix = "10.0.0.0/7" }), false},
		{"IPv4 /0", mod(func(r *Rules) { r.Deny[0].Prefix = "0.0.0.0/0" }), false},
		{"IPv6 /16 可以", mod(func(r *Rules) { r.Deny[0].Prefix = "2001::/16" }), true},
		{"IPv6 /15 太宽", mod(func(r *Rules) { r.Deny[0].Prefix = "2000::/15" }), false},
		{"IPv6 /0", mod(func(r *Rules) { r.Deny[0].Prefix = "::/0" }), false},
		{"IPv4 映射写法", mod(func(r *Rules) { r.Deny[0].Prefix = "::ffff:198.51.100.0/120" }), false},
		{"带区域", mod(func(r *Rules) { r.Deny[0].Prefix = "fe80::%eth0/64" }), false},
		{"never-block 可以很宽：IPv4 /0", mod(func(r *Rules) { r.NeverBlock = []string{"0.0.0.0/0"} }), true},
		{"never-block 可以很宽：IPv6 /7（唯一本地地址段）", mod(func(r *Rules) { r.NeverBlock = []string{"fc00::/7"} }), true},
		{"never-block 可以很宽：IPv6 /0", mod(func(r *Rules) { r.NeverBlock = []string{"::/0"} }), true},
		{"never-block 主机位", mod(func(r *Rules) { r.NeverBlock = []string{"203.0.113.9/24"} }), false},
		{"never-block 宽前缀也要规范（10.0.0.0/7 主机位为 0）", mod(func(r *Rules) { r.NeverBlock = []string{"10.0.0.0/7"} }), true},
		{"never-block 宽前缀主机位不为 0", mod(func(r *Rules) { r.NeverBlock = []string{"11.0.0.0/7"} }), false},
		{"never-block 映射写法", mod(func(r *Rules) { r.NeverBlock = []string{"::ffff:198.51.100.0/120"} }), false},
		{"deny 没有到期时间", mod(func(r *Rules) { r.Deny[0].ExpiresUnix = 0 }), false},
		{"deny 30 天", mod(func(r *Rules) { r.Deny[0].ExpiresUnix = exp(30 * 86400) }), true},
		{"deny 超过 30 天（按 30 天算，不拒绝）", mod(func(r *Rules) { r.Deny[0].ExpiresUnix = exp(30*86400 + 1) }), true},
		{"端口超上限", mod(func(r *Rules) {
			r.ServedPorts = nil
			for i := 0; i <= MaxServedPorts; i++ {
				r.ServedPorts = append(r.ServedPorts, 1+i)
			}
		}), false},
		{"关闭时不查列表内容", mod(func(r *Rules) { r.Enabled = false; r.Deny = []Deny{{Prefix: "x", ExpiresUnix: exp(0)}} }), true},
	}
	for _, c := range cases {
		_, err := c.r.Compile(testNow)
		if (err == nil) != c.ok {
			t.Errorf("%s：ok=%v，err=%v", c.name, c.ok, err)
		}
		if err != nil && !errors.Is(err, ErrBadRules) {
			t.Errorf("%s：错误应包 ErrBadRules：%v", c.name, err)
		}
	}
}

func TestCompileListLimits(t *testing.T) {
	r := baseRules()
	r.NeverBlock = nil
	for i := 0; i <= MaxNeverBlock; i++ {
		r.NeverBlock = append(r.NeverBlock, fmt.Sprintf("10.%d.%d.0/24", i/256, i%256))
	}
	if _, err := r.Compile(testNow); err == nil {
		t.Error("never-block 超过上限应拒绝")
	}
	r = baseRules()
	r.Deny = nil
	for i := 0; i <= MaxDeny; i++ {
		r.Deny = append(r.Deny, Deny{Prefix: fmt.Sprintf("%d.%d.%d.0/24", 11+i/65536, (i/256)%256, i%256), ExpiresUnix: exp(60)})
	}
	if _, err := r.Compile(testNow); err == nil {
		t.Error("deny 超过上限应拒绝")
	}
	r.Deny = r.Deny[:MaxDeny]
	if c, err := r.Compile(testNow); err != nil || len(c.Deny4) != MaxDeny {
		t.Errorf("刚好到上限应通过：%v", err)
	}
}

// deny 合计覆盖面上限：几百条 /8 就能封掉全网，单条宽度下限挡不住。重叠部分只算一次（按规整后的不相交元素算）。
func TestCompileDenyCoverCap(t *testing.T) {
	slash8s := func(n int) []Deny {
		var out []Deny
		for i := 0; i < n; i++ {
			out = append(out, Deny{Prefix: fmt.Sprintf("%d.0.0.0/8", 11+i), ExpiresUnix: exp(60)})
		}
		return out
	}
	slash16s6 := func(n int) []Deny {
		var out []Deny
		for i := 0; i < n; i++ {
			out = append(out, Deny{Prefix: fmt.Sprintf("2%03x::/16", i), ExpiresUnix: exp(60)})
		}
		return out
	}
	cases := []struct {
		name string
		deny []Deny
		ok   bool
	}{
		{"IPv4 正好 16 个 /8", slash8s(16), true},
		{"IPv4 16 个 /8 再加一个 /32", append(slash8s(16), Deny{Prefix: "203.0.113.7/32", ExpiresUnix: exp(60)}), false},
		{"IPv4 重叠只算一次", append(slash8s(16), Deny{Prefix: "11.1.0.0/16", ExpiresUnix: exp(600)}, Deny{Prefix: "12.0.0.0/8", ExpiresUnix: exp(60)}), true},
		{"IPv4 224 个 /8（全网）", slash8s(212), false},
		{"IPv6 正好 512 个 /16", slash16s6(512), true},
		{"IPv6 513 个 /16", slash16s6(513), false},
		{"两族各到上限互不影响", append(slash8s(16), slash16s6(512)...), true},
	}
	for _, tc := range cases {
		r := baseRules()
		r.Deny = tc.deny
		_, err := r.Compile(testNow)
		if (err == nil) != tc.ok {
			t.Errorf("%s：err=%v，应通过=%v", tc.name, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrBadRules) {
			t.Errorf("%s：应是 ErrBadRules：%v", tc.name, err)
		}
	}
}

func TestCompileNormalizesAndSplitsFamilies(t *testing.T) {
	r := baseRules()
	r.ServedPorts = []int{8443, 443, 443}
	r.NeverBlock = []string{"203.0.113.0/24", "203.0.113.128/25", "2001:db8::/32"}
	r.Deny = []Deny{
		{Prefix: "198.51.100.0/24", ExpiresUnix: exp(600)},
		{Prefix: "198.51.100.0/25", ExpiresUnix: exp(60)},
		{Prefix: "2001:db8:1::/48", ExpiresUnix: exp(120)},
	}
	c, err := r.Compile(testNow)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(c.Served) != "[443 8443]" {
		t.Errorf("端口应去重排序：%v", c.Served)
	}
	if fmt.Sprint(c.Never4) != "[203.0.113.0/24]" || fmt.Sprint(c.Never6) != "[2001:db8::/32]" {
		t.Errorf("never-block 应去掉被包含的并分族：%v %v", c.Never4, c.Never6)
	}
	if len(c.Deny4) != 1 || len(c.Deny6) != 1 {
		t.Errorf("deny 应去掉被包含且不更久的并分族：%v %v", c.Deny4, c.Deny6)
	}
}

// 全部 65536 个 IPv6 /16 合计正好 2^64 个 /64：先加后比会回绕成 0 而整份放行。
func TestCompileDenyCoverDoesNotWrap(t *testing.T) {
	r := baseRules()
	r.Deny = nil
	for i := 0; i < 1<<16; i++ {
		r.Deny = append(r.Deny, Deny{Prefix: fmt.Sprintf("%x::/16", i), ExpiresUnix: exp(60)})
	}
	if _, err := r.Compile(testNow); err == nil || !strings.Contains(err.Error(), "覆盖面") {
		t.Fatalf("全部 IPv6 /16 应因覆盖面被拒：%v", err)
	}
}

// 外层 /16 里套着有效期更长的 /128 时，助手把外层拆成不相交的段；比 /64 窄的碎片按所属 /64 去重后
// 与节点同口径（节点按原前缀累加：/16 记 2^48，/128 记 1）。这里节点合计正好等于上限，助手不能多算而整份拒收。
func TestCompileDenyCoverMatchesNodeForNestedNarrow(t *testing.T) {
	r := baseRules()
	r.Deny = nil
	for i := 0; i < 510; i++ {
		r.Deny = append(r.Deny, Deny{Prefix: fmt.Sprintf("2%03x::/16", i), ExpiresUnix: exp(60)})
	}
	// 再一个 /16 去掉其中一个 /64：拆成 /17 … /64 共 48 段，合计 2^48-1 个 /64。
	hole := netip.MustParseAddr("2400:0:0:5::")
	for bits := 17; bits <= 64; bits++ {
		b := hole.As16()
		b[(bits-1)/8] ^= 0x80 >> ((bits - 1) % 8)
		piece, _ := netip.AddrFrom16(b).Prefix(bits)
		r.Deny = append(r.Deny, Deny{Prefix: piece.String(), ExpiresUnix: exp(60)})
	}
	r.Deny = append(r.Deny,
		Deny{Prefix: "2500::/16", ExpiresUnix: exp(60)},
		Deny{Prefix: "2500::7/128", ExpiresUnix: exp(600)})
	var node uint64
	for _, d := range r.Deny {
		_, v6 := DenyCover(netip.MustParsePrefix(d.Prefix))
		node += v6
	}
	if node != MaxDenyCover6 {
		t.Fatalf("构造错了：节点口径合计 %d，应正好是上限 %d", node, MaxDenyCover6)
	}
	if _, err := r.Compile(testNow); err != nil {
		t.Fatalf("节点口径没超上限，助手不应拒收：%v", err)
	}
}
