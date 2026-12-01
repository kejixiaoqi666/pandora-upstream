package kernel

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pires/go-proxyproto"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/reality"
	"github.com/aegispanel/nodeagent/kernel/base"
)

// 防御数据质量一批（2026-11-09）：基础设施来源折桶、REALITY 拒绝子原因、auth_fail 凭据基数、可信前置的 PROXY protocol。

func TestDefenseConfigInfrastructureAndProxyFrom(t *testing.T) {
	c, err := ParseDefenseConfig([]byte(`{"infrastructure":["198.51.100.0/24","203.0.113.7"],"proxy_protocol":{"from":["192.0.2.0/28"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Infrastructure) != 2 || c.Infrastructure[1] != netip.MustParsePrefix("203.0.113.7/32") {
		t.Fatalf("infrastructure=%v", c.Infrastructure)
	}
	if len(c.ProxyProtocolFrom) != 1 || c.ProxyProtocolFrom[0] != netip.MustParsePrefix("192.0.2.0/28") {
		t.Fatalf("proxy_protocol.from=%v", c.ProxyProtocolFrom)
	}
	if p, ok := c.infrastructurePrefix(netip.MustParseAddr("192.0.2.9")); !ok || p != c.ProxyProtocolFrom[0] {
		t.Fatal("PROXY 可信前置也应算基础设施")
	}
	if _, ok := c.infrastructurePrefix(netip.MustParseAddr("192.0.2.99")); ok {
		t.Fatal("网段外的地址不该算基础设施")
	}
	if !neverBlocked(netip.MustParseAddr("198.51.100.9"), &c) {
		t.Fatal("基础设施网段应永不丢弃")
	}
	for _, bad := range []string{`{"infrastructure":["nope"]}`, `{"proxy_protocol":{"from":["300.1.1.1"]}}`, `{"proxy_protocol":{"bogus":1}}`} {
		if _, err := ParseDefenseConfig([]byte(bad)); err == nil {
			t.Fatalf("%s 应被拒绝", bad)
		}
	}
	many := make([]string, maxNeverBlock+1)
	for i := range many {
		many[i] = fmt.Sprintf("10.%d.%d.0/24", i>>8, i&255)
	}
	raw, _ := json.Marshal(map[string]any{"infrastructure": many})
	if _, err := ParseDefenseConfig(raw); err == nil {
		t.Fatalf("超过 %d 条应被拒绝", maxNeverBlock)
	}
	raw, _ = json.Marshal(map[string]any{"infrastructure": many[:maxNeverBlock]})
	if _, err := ParseDefenseConfig(raw); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseDefenseConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
}

// 基础设施来源：不计分、不进来源表，同网段同场景同入站折成一桶，source 是网段地址，带 infrastructure 标。
func TestInfrastructureSourcesFoldIntoOneBucket(t *testing.T) {
	g, clk := newTestGuard(t, func(c *DefenseConfig) {
		c.Infrastructure = []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
	})
	g.drainWindow("a", clk.now())
	for i := 0; i < 50; i++ {
		g.signal(tcpAddr(fmt.Sprintf("198.51.100.%d", i+1)), ScenarioAuthFail, "in")
	}
	g.signal(tcpAddr("198.51.100.7"), ScenarioTLSGarbage, "in")
	g.signal(tcpAddr("203.0.113.5"), ScenarioAuthFail, "in")
	w := g.drainWindow("a", clk.now())
	if len(w.Buckets) != 3 {
		t.Fatalf("应只有 3 个桶（入口两个场景各一桶 + 陌生来源一桶），实际 %d：%+v", len(w.Buckets), w.Buckets)
	}
	b := findBucket(w, "198.51.100.0", ScenarioAuthFail, "in")
	if b == nil || b.Count != 50 || !b.Infrastructure || b.Level != 0 {
		t.Fatalf("入口桶：%+v", b)
	}
	if b := findBucket(w, "203.0.113.5", ScenarioAuthFail, "in"); b == nil || b.Infrastructure {
		t.Fatalf("陌生来源不该带 infrastructure 标：%+v", b)
	}
	if lvl := levelOfSource(g, "198.51.100.30"); lvl != 0 {
		t.Fatalf("入口来源不该被计分，级别 %d", lvl)
	}
	if st := g.stats("a"); st.TrackedSources != 1 {
		t.Fatalf("来源表里只该有陌生来源那一条，实际 %d", st.TrackedSources)
	}
}

func TestSignalExtraOfErrorChain(t *testing.T) {
	rej := &reality.RejectedError{Reason: errors.New("x"), Detail: reality.RejectSNI}
	if x := signalExtraOf(fmt.Errorf("wrap: %w", rej)); x.detail != uint8(reality.RejectSNI) || x.hasCred {
		t.Fatalf("%+v", x)
	}
	attempt := base.MarkAuthAttempt(errors.New("auth"), []byte("user-a"))
	if x := signalExtraOf(attempt); !x.hasCred || x.cred != base.CredentialHash([]byte("user-a")) || x.detail != 0 {
		t.Fatalf("%+v", x)
	}
	if x := signalExtraOf(base.MarkAuthAttempt(errors.New("auth"), nil)); x.hasCred {
		t.Fatal("没有凭据不该记哈希")
	}
	if base.ClassifyConnError(attempt) != base.ConnErrAuth {
		t.Fatal("带凭据的认证错误仍应归 auth")
	}
}

// 凭据基数：同一凭据反复试算 1，换凭据各算一个，上限 32；子原因不同的信号分桶。
func TestBucketDistinctCredentialsAndDetail(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("a", clk.now())
	same := signalExtra{cred: 7, hasCred: true}
	for i := 0; i < 5; i++ {
		g.signalEx(tcpAddr("203.0.113.1"), ScenarioAuthFail, "in", same)
	}
	for i := 0; i < 40; i++ {
		g.signalEx(tcpAddr("203.0.113.2"), ScenarioAuthFail, "in", signalExtra{cred: uint16(1000 + i), hasCred: true})
	}
	g.signalEx(tcpAddr("203.0.113.3"), ScenarioRealityReject, "in", signalExtra{detail: uint8(reality.RejectSNI)})
	g.signalEx(tcpAddr("203.0.113.3"), ScenarioRealityReject, "in", signalExtra{detail: uint8(reality.RejectAuth)})
	g.signalEx(tcpAddr("203.0.113.3"), ScenarioRealityReject, "in", signalExtra{detail: uint8(reality.RejectAuth)})
	w := g.drainWindow("a", clk.now())
	if b := findBucket(w, "203.0.113.1", ScenarioAuthFail, "in"); b == nil || b.Count != 5 || b.DistinctCredentials != 1 {
		t.Fatalf("同一凭据：%+v", b)
	}
	if b := findBucket(w, "203.0.113.2", ScenarioAuthFail, "in"); b == nil || b.Count != 40 || b.DistinctCredentials != credSetMax {
		t.Fatalf("换凭据应封顶 %d：%+v", credSetMax, b)
	}
	// 封顶靠的是显式判断，不是数组越界被 recover 兜住（那也算防御层内部 panic，会累计到熄火阈值）。
	if n := g.panics.Load(); n != 0 {
		t.Fatalf("记凭据不该触发防御层 panic：%d 次", n)
	}
	var details []uint8
	for _, b := range w.Buckets {
		if b.Source == "203.0.113.3" {
			details = append(details, b.Detail)
			if (b.Detail == uint8(reality.RejectAuth)) != (b.Count == 2) {
				t.Fatalf("子原因桶的计数不对：%+v", b)
			}
		}
	}
	if len(details) != 2 {
		t.Fatalf("不同子原因应分成两桶：%v", details)
	}
}

// 经真 Trojan 入站：3 个不同的错口令 → 一个来源的 auth_fail 桶里 distinct_credentials=3；再用同一口令 3 次仍是 3。
func TestTrojanAuthFailCountsDistinctCredentials(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("a", clk.now())
	addr := startScenarioTrojan(t, nil)
	try := func(password string) {
		t.Helper()
		conn, _, err := dialTrojanTLSClient(addr, "plain", []string{"http/1.1"})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		header := []byte(trojanPasswordProof(password) + "\r\n")
		header = append(header, 1, 1, 127, 0, 0, 1, 1, 187, '\r', '\n')
		_, _ = conn.Write(header)
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = io.Copy(io.Discard, conn)
	}
	before := ScenarioCounts()
	for _, pw := range []string{"wrong-1", "wrong-2", "wrong-3", "wrong-3", "wrong-3"} {
		try(pw)
	}
	deadline := time.Now().Add(5 * time.Second)
	for ScenarioCounts()[ScenarioAuthFail]-before[ScenarioAuthFail] < 5 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	w := g.drainWindow("a", clk.now())
	var got *core.DefenseBucket
	for i := range w.Buckets {
		if w.Buckets[i].Scenario == uint8(ScenarioAuthFail) && w.Buckets[i].Source == "127.0.0.1" {
			got = &w.Buckets[i]
		}
	}
	if got == nil || got.Count < 5 || got.DistinctCredentials != 3 {
		t.Fatalf("auth_fail 桶：%+v（全部桶 %+v）", got, w.Buckets)
	}
}

// 经真 REALITY 监听器：明文 HTTP 记 RejectNotTLS，真 TLS ClientHello 带错 SNI 记 RejectSNI。
func TestRealityRejectDetailReachesBucket(t *testing.T) {
	g, clk := newTestGuard(t)
	g.drainWindow("a", clk.now())
	dest := startProbeDest(t)
	priv := make([]byte, 32)
	if _, err := rand.Read(priv); err != nil {
		t.Fatal(err)
	}
	ln := startRealityProbeListener(t, dest, priv)
	ln.SetHandshakeErrorHandler(connErrorReporter{tag: "reality-in", protocol: "vless"}.realityHandshake)
	before := ScenarioCounts()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("GET / HTTP/1.1\r\nHost: dest.example.com\r\n\r\n"))
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = io.Copy(io.Discard, c)
	_ = c.Close()
	scenarioWait(t, ScenarioRealityReject, before, 3*time.Second)

	before = ScenarioCounts()
	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = raw.SetDeadline(time.Now().Add(2 * time.Second))
	_ = tls.Client(raw, &tls.Config{ServerName: "wrong.example.com", InsecureSkipVerify: true}).Handshake()
	_ = raw.Close()
	scenarioWait(t, ScenarioRealityReject, before, 3*time.Second)

	w := g.drainWindow("a", clk.now())
	seen := map[uint8]bool{}
	for _, b := range w.Buckets {
		if b.Scenario == uint8(ScenarioRealityReject) {
			seen[b.Detail] = true
		}
	}
	if !seen[uint8(reality.RejectNotTLS)] || !seen[uint8(reality.RejectSNI)] {
		t.Fatalf("应看到 RejectNotTLS 与 RejectSNI 两个子原因，实际 %v（桶 %+v）", seen, w.Buckets)
	}
}

// ---- PROXY protocol ----

// proxyLoop 起一个真 TCP 监听并跑 runAcceptLoop，handle 把连接交给 got。
func proxyLoop(t *testing.T) (string, <-chan net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	got := make(chan net.Conn, 16)
	go runAcceptLoop(done, ln.Accept, func(c net.Conn) { got <- c })
	t.Cleanup(func() { close(done); _ = ln.Close() })
	return ln.Addr().String(), got
}

func proxyHeaderV2(src, dst *net.TCPAddr) []byte {
	var buf bytes.Buffer
	_, _ = proxyproto.HeaderProxyFromAddrs(2, src, dst).WriteTo(&buf)
	return buf.Bytes()
}

func waitConn(t *testing.T, got <-chan net.Conn) net.Conn {
	t.Helper()
	select {
	case c := <-got:
		return c
	case <-time.After(3 * time.Second):
		t.Fatal("连接没交到 handle")
		return nil
	}
}

func readLine(t *testing.T, c net.Conn) string {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	s, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(s)
}

// expectClosed 断言对端在 3 秒内关掉了连接（读到 EOF / RST），而不是读超时——超时意味着连接还挂着在等头。
func expectClosed(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, err := c.Read(make([]byte, 1))
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("连接应被对端关掉，实际 err=%v", err)
	}
}

// proxyConn 的透明性：bufio 里还有字节就不透明（splice 会漏掉它们），吐完才交出底层连接。
func TestProxyConnTransparentOnlyWhenDrained(t *testing.T) {
	inner := tcpConn("127.0.0.1")
	r := bufio.NewReader(strings.NewReader("ab"))
	if _, err := r.Peek(2); err != nil {
		t.Fatal(err)
	}
	pc := &proxyConn{Conn: inner, r: r, remote: inner.addr}
	if pc.TransparentConn() != nil {
		t.Fatal("缓冲里还有字节时不该透明")
	}
	if _, err := io.ReadFull(pc, make([]byte, 2)); err != nil {
		t.Fatal(err)
	}
	if pc.TransparentConn() != net.Conn(inner) {
		t.Fatal("缓冲吐完后应交出底层连接")
	}
}

func TestProxyProtocolTrustedSourceRewritesRemote(t *testing.T) {
	newTestGuard(t, func(c *DefenseConfig) {
		c.ProxyProtocolFrom = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	})
	addr, got := proxyLoop(t)
	src := &net.TCPAddr{IP: net.ParseIP("203.0.113.9"), Port: 4321}
	dst := &net.TCPAddr{IP: net.ParseIP("198.51.100.1"), Port: 443}

	t.Run("v2 头换成真实地址，头后的字节原样交付", func(t *testing.T) {
		client, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		_, _ = client.Write(append(proxyHeaderV2(src, dst), []byte("hello\n")...))
		c := waitConn(t, got)
		defer c.Close()
		if ra, ok := c.RemoteAddr().(*net.TCPAddr); !ok || !ra.IP.Equal(src.IP) || ra.Port != 4321 {
			t.Fatalf("RemoteAddr=%v", c.RemoteAddr())
		}
		if s := readLine(t, c); s != "hello" {
			t.Fatalf("负载=%q", s)
		}
		// 缓冲吐完后对转发透明（splice 能拿到底层 TCP）。
		if tc, ok := c.(core.TransparentConn); !ok || tc.TransparentConn() == nil {
			t.Fatal("缓冲吐完后应透出底层连接")
		}
	})

	t.Run("v1 文本头同样认", func(t *testing.T) {
		client, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		_, _ = io.WriteString(client, "PROXY TCP4 203.0.113.10 198.51.100.1 5555 443\r\nhi\n")
		c := waitConn(t, got)
		defer c.Close()
		if ra, ok := c.RemoteAddr().(*net.TCPAddr); !ok || ra.IP.String() != "203.0.113.10" || ra.Port != 5555 {
			t.Fatalf("RemoteAddr=%v", c.RemoteAddr())
		}
		if s := readLine(t, c); s != "hi" {
			t.Fatalf("负载=%q", s)
		}
	})

	t.Run("可信前置没带头：按前置自己的地址服务，字节不丢", func(t *testing.T) {
		client, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		_, _ = io.WriteString(client, "GET / HTTP/1.0\n")
		c := waitConn(t, got)
		defer c.Close()
		if ra, ok := c.RemoteAddr().(*net.TCPAddr); !ok || !ra.IP.IsLoopback() {
			t.Fatalf("RemoteAddr=%v", c.RemoteAddr())
		}
		if s := readLine(t, c); s != "GET / HTTP/1.0" {
			t.Fatalf("负载=%q", s)
		}
	})

	t.Run("LOCAL 命令（前置自己的健康检查）保留前置地址", func(t *testing.T) {
		client, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		// LOCAL 帧也可以带地址块（规范说只是信息，接收方必须用真实连接的端点），不能拿它当客户端地址。
		h := proxyproto.Header{Version: 2, Command: proxyproto.LOCAL, TransportProtocol: proxyproto.TCPv4, SourceAddr: src, DestinationAddr: dst}
		if _, err := h.WriteTo(client); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(client, "ping\n")
		c := waitConn(t, got)
		defer c.Close()
		if ra, ok := c.RemoteAddr().(*net.TCPAddr); !ok || !ra.IP.IsLoopback() {
			t.Fatalf("RemoteAddr=%v", c.RemoteAddr())
		}
		if s := readLine(t, c); s != "ping" {
			t.Fatalf("负载=%q", s)
		}
	})

	t.Run("头非法：关连接，不交给 handle", func(t *testing.T) {
		errsBefore, panicsBefore := proxyHeaderErrors.Load(), connHandlerPanics.Load()
		client, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		_, _ = io.WriteString(client, "PROXY TCP4 not-an-ip x y z\r\n")
		expectClosed(t, client)
		select {
		case c := <-got:
			_ = c.Close()
			t.Fatal("非法头不该交给 handle")
		case <-time.After(300 * time.Millisecond):
		}
		if proxyHeaderErrors.Load() != errsBefore+1 || connHandlerPanics.Load() != panicsBefore {
			t.Fatalf("非法头应计一次 header 错误、不该靠 panic 兜底：errors %d→%d panics %d→%d",
				errsBefore, proxyHeaderErrors.Load(), panicsBefore, connHandlerPanics.Load())
		}
	})

	t.Run("等头超时也不卡住 accept 循环", func(t *testing.T) {
		silent, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer silent.Close()
		client, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		_, _ = client.Write(append(proxyHeaderV2(src, dst), []byte("after\n")...))
		c := waitConn(t, got)
		defer c.Close()
		if s := readLine(t, c); s != "after" {
			t.Fatalf("负载=%q", s)
		}
	})
}

// 不在可信名单里的来源（名单非空、只是没有它）：PROXY 头只是普通字节，来源地址不变（谁也伪造不了来源）。
func TestProxyProtocolUntrustedSourceIsPlainData(t *testing.T) {
	newTestGuard(t, func(c *DefenseConfig) {
		c.ProxyProtocolFrom = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	})
	addr, got := proxyLoop(t)
	client, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_, _ = io.WriteString(client, "PROXY TCP4 203.0.113.10 198.51.100.1 5555 443\r\n")
	c := waitConn(t, got)
	defer c.Close()
	if ra, ok := c.RemoteAddr().(*net.TCPAddr); !ok || !ra.IP.IsLoopback() {
		t.Fatalf("RemoteAddr=%v", c.RemoteAddr())
	}
	if s := readLine(t, c); !strings.HasPrefix(s, "PROXY TCP4") {
		t.Fatalf("头应原样当数据交付：%q", s)
	}
}

// 面板的 L4 丢弃规则按真实客户端地址判：前置本身永不丢，但头里的客户端命中规则就关。
func TestProxyProtocolAppliesRulesToRealClient(t *testing.T) {
	resetRules(t)
	newTestGuard(t, func(c *DefenseConfig) {
		c.Levels[LevelL4] = DefenseEnforce
		c.ProxyProtocolFrom = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	})
	k := newRulesKit(t)
	nc := &NativeCore{}
	if _, err := nc.ApplyPanelRules("p", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", 4)))); err != nil {
		t.Fatal(err)
	}
	addr, got := proxyLoop(t)
	dst := &net.TCPAddr{IP: net.ParseIP("198.51.100.1"), Port: 443}

	blocked, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Close()
	_, _ = blocked.Write(append(proxyHeaderV2(&net.TCPAddr{IP: net.ParseIP("203.0.113.9"), Port: 1}, dst), []byte("x\n")...))
	expectClosed(t, blocked)
	select {
	case c := <-got:
		_ = c.Close()
		t.Fatal("被丢弃的连接不该交给 handle")
	case <-time.After(300 * time.Millisecond):
	}
	if ruleDrops.Load() != 1 {
		t.Fatalf("rule_drops=%d", ruleDrops.Load())
	}

	allowed, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer allowed.Close()
	_, _ = allowed.Write(append(proxyHeaderV2(&net.TCPAddr{IP: net.ParseIP("192.0.2.9"), Port: 1}, dst), []byte("ok\n")...))
	c := waitConn(t, got)
	defer c.Close()
	if s := readLine(t, c); s != "ok" {
		t.Fatalf("负载=%q", s)
	}
}

// 同时在等头的连接数有上限，超出的直接关，不堆 goroutine。
func TestProxyProtocolPendingCapped(t *testing.T) {
	newTestGuard(t, func(c *DefenseConfig) {
		c.ProxyProtocolFrom = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	})
	// proxyPending 是全进程的计数：前面用例的连接 goroutine 要等交出连接（或等头超时）后才减，可能晚于本用例开始。
	// 先等它们收尾再接管计数，否则它们的 -1 会记到这里；收尾只减自己加的，不 Store(0) 抹掉别人的记账。
	deadline := time.Now().Add(proxyHeaderTimeout + 2*time.Second)
	for proxyPending.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("前面用例留下的等头连接没有收尾：%d", proxyPending.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// 再把计数顶到上限，模拟 proxyPendingMax 条连接都在等头。
	proxyPending.Add(proxyPendingMax)
	t.Cleanup(func() { proxyPending.Add(-proxyPendingMax) })
	addr, got := proxyLoop(t)
	client, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	expectClosed(t, client)
	select {
	case c := <-got:
		_ = c.Close()
		t.Fatal("超出上限的连接不该交给 handle")
	case <-time.After(200 * time.Millisecond):
	}
	if proxyPending.Load() != proxyPendingMax {
		t.Fatalf("被拒的连接不该改变计数：%d", proxyPending.Load())
	}
}

// 经真 Trojan 入站 + PROXY 头：认证失败的来源记成头里的客户端地址，而不是前置地址。
func TestProxyProtocolRealInboundAttributesSignalToClient(t *testing.T) {
	g, clk := newTestGuard(t, func(c *DefenseConfig) {
		c.ProxyProtocolFrom = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	})
	g.drainWindow("a", clk.now())
	addr := startScenarioTrojan(t, nil)
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Write(proxyHeaderV2(&net.TCPAddr{IP: net.ParseIP("203.0.113.77"), Port: 40000}, &net.TCPAddr{IP: net.ParseIP("198.51.100.1"), Port: 443})); err != nil {
		t.Fatal(err)
	}
	before := ScenarioCounts()
	conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
	if err := conn.Handshake(); err != nil {
		t.Fatal(err)
	}
	header := []byte(trojanPasswordProof("not-a-user") + "\r\n")
	header = append(header, 1, 1, 127, 0, 0, 1, 1, 187, '\r', '\n')
	_, _ = conn.Write(header)
	_ = raw.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.Copy(io.Discard, conn)
	scenarioWait(t, ScenarioAuthFail, before, 3*time.Second)
	w := g.drainWindow("a", clk.now())
	var sources []string
	for _, b := range w.Buckets {
		if b.Scenario == uint8(ScenarioAuthFail) {
			sources = append(sources, b.Source)
		}
	}
	if len(sources) != 1 || sources[0] != "203.0.113.77" {
		t.Fatalf("auth_fail 的来源应是 PROXY 头里的客户端：%v", sources)
	}
}
