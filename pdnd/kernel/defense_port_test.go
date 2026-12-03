package kernel

import (
	"net"
	"testing"
	"time"
)

func observeAll(ports ...uint16) portTrack {
	var p portTrack
	for _, port := range ports {
		p.observe(port)
	}
	return p
}

func TestPortTrackClassifiesSteps(t *testing.T) {
	cases := []struct {
		name             string
		ports            []uint16
		pairs, same, seq uint32
	}{
		{"空", nil, 0, 0, 0},
		{"只有一次不成对", []uint16{40000}, 0, 0, 0},
		{"固定端口", []uint16{40000, 40000, 40000, 40000}, 3, 3, 0},
		{"步长 1", []uint16{50000, 50001, 50002, 50003}, 3, 0, 3},
		{"步长 2（Linux 常见）", []uint16{50000, 50002, 50004}, 2, 0, 2},
		{"步长恰好 4 算顺序", []uint16{50000, 50004}, 1, 0, 1},
		{"步长 5 不算顺序", []uint16{50000, 50005}, 1, 0, 0},
		{"回退不算顺序", []uint16{50004, 50003, 50002}, 2, 0, 0},
		{"随机端口", []uint16{51234, 33001, 60555, 40123, 47001}, 4, 0, 0},
		{"端口 0 不采样也不打断链", []uint16{40000, 0, 40000, 0, 0, 40001}, 2, 1, 1},
		{"端口 65535 不溢出", []uint16{65534, 65535, 65535}, 2, 1, 1},
	}
	for _, c := range cases {
		p := observeAll(c.ports...)
		if p.pairs != c.pairs || p.same != c.same || p.seq != c.seq {
			t.Errorf("%s：pairs/same/seq = %d/%d/%d，期望 %d/%d/%d", c.name, p.pairs, p.same, p.seq, c.pairs, c.same, c.seq)
		}
	}
}

func TestPortTrackPairsSaturate(t *testing.T) {
	p := portTrack{last: 40000, pairs: ^uint32(0)}
	p.observe(40000)
	if p.pairs != ^uint32(0) {
		t.Fatalf("pairs 到顶后不应回绕：%d", p.pairs)
	}
}

func TestAddrPort(t *testing.T) {
	if got := addrPort(&net.TCPAddr{IP: net.ParseIP("203.0.113.1"), Port: 51000}); got != 51000 {
		t.Errorf("TCP 端口 = %d", got)
	}
	if got := addrPort(&net.UDPAddr{IP: net.ParseIP("203.0.113.1"), Port: 51000}); got != 0 {
		t.Errorf("UDP 来源可伪造，不该取端口：%d", got)
	}
	if got := addrPort(nil); got != 0 {
		t.Errorf("nil = %d", got)
	}
	for _, bad := range []int{0, -1, 65536, 65537, 100000, 1 << 20} {
		if got := addrPort(&net.TCPAddr{IP: net.ParseIP("203.0.113.1"), Port: bad}); got != 0 {
			t.Errorf("越界端口 %d 应得 0，实际 %d", bad, got)
		}
	}
	for _, good := range []int{1, 65535} {
		if got := addrPort(&net.TCPAddr{IP: net.ParseIP("203.0.113.1"), Port: good}); int(got) != good {
			t.Errorf("边界端口 %d 应原样返回，实际 %d", good, got)
		}
	}
	if got := addrPort(&net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 443}); got != 443 {
		t.Errorf("IPv6 端口 = %d", got)
	}
	if got := addrPort(strAddr("198.51.100.4:4242")); got != 4242 {
		t.Errorf("其他地址类型按字符串解析：%d", got)
	}
	if got := addrPort(strAddr("pipe-no-port")); got != 0 {
		t.Errorf("解析不了应得 0：%d", got)
	}
}

type strAddr string

func (a strAddr) Network() string { return "x" }
func (a strAddr) String() string  { return string(a) }

func tcpAddrPort(ip string, port int) net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(ip), Port: port}
}

// 摘要从信号一路带到取走的窗口：固定端口、顺序端口、随机端口各自落在对应的桶里。
func TestDefenseWindowCarriesPortSummary(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("p", clk.now())
	for i := 0; i < 6; i++ {
		g.signal(tcpAddrPort("198.51.100.1", 44444), ScenarioTLSGarbage, "in")
		g.signal(tcpAddrPort("198.51.100.2", 50000+i), ScenarioTLSGarbage, "in")
		g.signal(tcpAddrPort("198.51.100.3", 33000+i*4000), ScenarioTLSGarbage, "in")
		clk.advance(time.Second)
	}
	w := g.drainWindow("p", clk.now())
	if b := findBucket(w, "198.51.100.1", ScenarioTLSGarbage, "in"); b == nil || b.PortPairs != 5 || b.PortSame != 5 || b.PortSeq != 0 {
		t.Fatalf("固定端口桶不对：%+v", b)
	}
	if b := findBucket(w, "198.51.100.2", ScenarioTLSGarbage, "in"); b == nil || b.PortPairs != 5 || b.PortSame != 0 || b.PortSeq != 5 {
		t.Fatalf("顺序端口桶不对：%+v", b)
	}
	if b := findBucket(w, "198.51.100.3", ScenarioTLSGarbage, "in"); b == nil || b.PortPairs != 5 || b.PortSame != 0 || b.PortSeq != 0 {
		t.Fatalf("随机端口桶不对：%+v", b)
	}
	g.signal(tcpAddrPort("198.51.100.1", 44444), ScenarioTLSGarbage, "in")
	next := g.drainWindow("p", clk.now())
	if b := findBucket(next, "198.51.100.1", ScenarioTLSGarbage, "in"); b == nil || b.PortPairs != 0 {
		t.Fatalf("新窗口的摘要要从零开始：%+v", b)
	}
}

// 每个桶各比各的：同一来源在两个场景里交替失败，端口链互不串。
func TestDefenseWindowPortChainsArePerBucket(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("p", clk.now())
	for i := 0; i < 4; i++ {
		g.signal(tcpAddrPort("198.51.100.5", 40000), ScenarioTLSGarbage, "in")
		g.signal(tcpAddrPort("198.51.100.5", 50000+i*1000), ScenarioAuthFail, "in")
	}
	w := g.drainWindow("p", clk.now())
	if b := findBucket(w, "198.51.100.5", ScenarioTLSGarbage, "in"); b == nil || b.PortSame != 3 {
		t.Fatalf("tls 桶应是固定端口：%+v", b)
	}
	if b := findBucket(w, "198.51.100.5", ScenarioAuthFail, "in"); b == nil || b.PortSame != 0 || b.PortSeq != 0 {
		t.Fatalf("auth 桶端口各不相同：%+v", b)
	}
}

// UDP 来源可伪造：不采样；多端口合成信号不重复采样。
func TestDefenseWindowPortSkipsUDPAndSynthetic(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("p", clk.now())
	for i := 0; i < 4; i++ {
		g.signal(&net.UDPAddr{IP: net.ParseIP("198.51.100.6"), Port: 40000}, ScenarioTLSGarbage, "in")
	}
	// 合成信号要在同一窗口里触发两次，才看得出它有没有重复采样（第一次采样不成对）。
	for round := 0; round < 2; round++ {
		for i := 0; i < sourceMultiPortTags; i++ {
			g.signal(tcpAddrPort("198.51.100.7", 40000), ScenarioProtocolGarbage, "in-"+string(rune('a'+i)))
		}
		clk.advance(sourceMultiPortWindow + time.Second)
	}
	w := g.drainWindow("p", clk.now())
	if b := findBucket(w, "198.51.100.6", ScenarioTLSGarbage, "in"); b == nil || b.PortPairs != 0 || !b.ObserveOnly {
		t.Fatalf("UDP 桶不该有端口摘要：%+v", b)
	}
	if b := findBucket(w, "198.51.100.7", ScenarioMultiPort, ""); b == nil || b.PortPairs != 0 {
		t.Fatalf("多端口合成桶不该采样：%+v", b)
	}
}

// IPv6 来源取 /64 合并，同一 /64 里不同地址的连接共用一条端口链。
func TestDefenseWindowPortIPv6SharesChain(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("p", clk.now())
	g.signal(tcpAddrPort("2001:db8:1:2::1", 45000), ScenarioTLSGarbage, "in")
	g.signal(tcpAddrPort("2001:db8:1:2::2", 45000), ScenarioTLSGarbage, "in")
	g.signal(tcpAddrPort("2001:db8:1:2:9::3", 45001), ScenarioTLSGarbage, "in")
	w := g.drainWindow("p", clk.now())
	if b := findBucket(w, "2001:db8:1:2::", ScenarioTLSGarbage, "in"); b == nil || b.PortPairs != 2 || b.PortSame != 1 || b.PortSeq != 1 {
		t.Fatalf("IPv6 /64 桶不对：%+v", b)
	}
}
