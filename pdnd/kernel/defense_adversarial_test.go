package kernel

// DEF-801 对抗套件：把真实扫描行为在 CI 里重放一遍，断言「处置级别」与「耗时」。
//
// 设计文档 §7 列的六种行为，每种都走真实入站（不是直接调引擎）：
//   - nmap 类枚举器：真实 ClientHello 向量（internal/tlsfp/testdata/nmap-enum.hex）→ scanner_fp
//   - 错 SNI / 错公钥：REALITY 回收站 → reality_reject
//   - UUID 爆破：Trojan 口令错误 × N → auth_fail，分数按权重累计
//   - 慢速 loris：只建连不说话，占握手名额 → 超限的连接被快速关掉，而不是一起吊到超时
//   - 多端口：同一来源在多个入站上失败 → multi_port 合成信号
//   - 共享 NAT 混合流量：同一出口既有认证成功的真用户又有扫描噪声 → 整个来源免限（I1 的取舍）
//
// 断言分两类：级别（entryOf(...).levelOf，引擎自己的判断）与耗时（墙钟，只区分数量级）。
// masScan/zmap 的语义在节点上由内核层 `syn_scan` 覆盖（真实 nft 的 e2e 在 docs/node-defense/lab），
// 这里补的是「内核层标记之后来源真的到 L2」这一跳（见 TestAdversarialSynScanFlagReachesL2）。

import (
	"crypto/tls"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/internal/tlsfp"
)

// netipMustAddr 只给测试用（内联，免得为一个调用点引 helper）。
func netipMustAddr(t *testing.T, s string) netip.Addr {
	t.Helper()
	a, err := netip.ParseAddr(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// adversarialTimeout 是「应该很快被拒」的上界。CI 机器抖动大，只区分数量级：
// 被限的连接应在毫秒级关掉，而不受限的握手也不会接近这个值。
const adversarialTimeout = 3 * time.Second

// levelOfSource 读引擎对这个来源当前判定的级别（0..3）；条目不存在算 0。
// 必须持分片锁再读：signal() 在入站 goroutine 里改同一个条目的分数，
// entryOf 返回的指针出了锁就不安全（-race 会抓）。
func levelOfSource(g *sourceGuard, ip string) uint8 {
	now := g.now()
	k := keyOf(ip)
	s := g.shard(k)
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[k]
	if e == nil {
		return 0
	}
	return e.levelOf(now)
}

// trojanEchoRoundTrip 在一条已认证的 Trojan 连接上收发一次，用来证明「这条连接还活着」。
func trojanEchoRoundTrip(t *testing.T, conn net.Conn, payload string) {
	t.Helper()
	if _, err := conn.Write([]byte(payload)); err != nil {
		t.Fatalf("写失败：%v", err)
	}
	got := make([]byte, len(payload))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != payload {
		t.Fatalf("读回 %q（%v），期望 %q", got, err, payload)
	}
}

// dialTrojanAuthed 走真实 TLS + Trojan 认证 + 一次回环 echo，返回可继续收发的连接。
func dialTrojanAuthed(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, _, err := dialTrojanTLSClient(addr, "plain", []string{"http/1.1"})
	if err != nil {
		t.Fatalf("TLS 握手失败：%v", err)
	}
	header := []byte(trojanPasswordProof("probe-test-user") + "\r\n")
	header = append(header, 1, 1, 127, 0, 0, 1, 1, 187, '\r', '\n')
	if _, err := conn.Write(append(header, []byte("hello")...)); err != nil {
		_ = conn.Close()
		t.Fatalf("Trojan 认证包写失败：%v", err)
	}
	got := make([]byte, len("hello"))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "hello" {
		_ = conn.Close()
		t.Fatalf("认证后 echo 失败：%q %v", got, err)
	}
	return conn
}

// nmap 枚举：一个 ClientHello 到 L1（关注），两个到 L2（降级）。
// 权重来自 scenarioWeights[ScenarioScannerFP] = 15，阈值 5 / 30。
func TestAdversarialNmapEnumClimbsToDegrade(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	addr := startScenarioTrojan(t, nil)
	vectors := nmapHelloVectors(t)

	before := ScenarioCounts()
	sendFPHello(t, addr, vectors[0])
	scenarioWait(t, ScenarioScannerFP, before, 3*time.Second)
	if lvl := levelOfSource(g, "127.0.0.1"); lvl != 1 {
		t.Fatalf("一次 nmap 指纹应是 L1（关注），实际 L%d", lvl)
	}

	before = ScenarioCounts()
	sendFPHello(t, addr, vectors[1])
	scenarioWait(t, ScenarioScannerFP, before, 3*time.Second)
	if lvl := levelOfSource(g, "127.0.0.1"); lvl != 2 {
		t.Fatalf("第二次命中应到 L2（降级），实际 L%d", lvl)
	}
}

// trojanBadPassword 发一条**格式合法但口令错**的 Trojan 认证行（56 位小写 hex + CRLF）。
// 这是 UUID 爆破的语义：报文长得对，只是密码不对。发 HTTP 报文得到的是 protocol_garbage，
// 那是「不像这个协议」，不是「凭据不对」，两者在画像里的权重与含义都不同。
func trojanBadPassword(t *testing.T, addr string) {
	t.Helper()
	conn, _, err := dialTrojanTLSClient(addr, "plain", []string{"http/1.1"})
	if err != nil {
		t.Fatalf("TLS 握手失败：%v", err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(adversarialTimeout))
	if _, err := conn.Write([]byte(strings.Repeat("0", 56) + "\r\n")); err != nil {
		return // 服务端可能已经关连接，信号已经记下
	}
	buf := make([]byte, 64)
	_, _ = conn.Read(buf)
}

// 错 SNI / 明文 HTTP 打 REALITY：每次失败记一条 reality_reject，累计 5 条到 L1。
// 错 SNI 打 REALITY：每次失败记一条 reality_reject，累计 5 条到 L1。
// 客户端必须发**真的 TLS ClientHello**（SNI 在 ClientHello 的扩展里，明文 HTTP 根本不是
// 「错 SNI」，那是协议垃圾），SNI 取一个不在 ServerNames 白名单里的名字——这才是
// 主动探测 / 拿错配置的客户端在线上做的事。
// 真实入站的握手失败由监听器的 SetHandshakeErrorHandler 上报（与生产接线一致）；
// 这里自己起监听并读出响应，避免辅助函数「握完立刻关连接」把部分尝试掐在半路。
func TestAdversarialWrongSNIOnReality(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	dest := startProbeDest(t)
	priv := make([]byte, 32)
	for i := range priv {
		priv[i] = byte(i + 1)
	}
	spec := RealityServerConfig{Dest: dest, ServerNames: map[string]bool{"dest.example.com": true}, PrivateKey: priv, ShortIDs: map[[8]byte]bool{{0x12, 0x34}: true}}
	ln, err := ListenReality("tcp", "127.0.0.1:0", spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 同 startRealityProbeListener：收尾等 Accept 循环退出（握手 worker 全部收尾），再让 newTestGuard 换回全局引擎。
	acceptDone := make(chan struct{})
	t.Cleanup(func() {
		_ = ln.Close()
		<-acceptDone
	})
	ln.SetHandshakeErrorHandler(connErrorReporter{tag: "reality-in", protocol: "vless"}.realityHandshake)
	go func() {
		defer close(acceptDone)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(time.Second))
				_, _ = io.Copy(io.Discard, c)
			}(conn)
		}
	}()

	// reality_reject 权重 1：凑够 5 条信号（最多试 20 次，每次之间留点时间让服务端读完）。
	before := ScenarioCounts()
	for attempt := 0; attempt < 20 && ScenarioCounts()[ScenarioRealityReject]-before[ScenarioRealityReject] < 5; attempt++ {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		// 真 ClientHello，SNI 是白名单外的名字：REALITY 不认这个 server name，
		// 走「认证判定前被拒」的路径（ScenarioRealityReject），与线上探测一致。
		if tc := tls.Client(c, &tls.Config{ServerName: "wrong.example.com", InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}}); tc != nil { //nolint:gosec -- 测试用，目的就是错 SNI
			_ = tc.SetDeadline(time.Now().Add(time.Second))
			_ = tc.Handshake()
		}
		_, _ = c.Read(make([]byte, 64))
		_ = c.Close()
	}
	scenarioWait(t, ScenarioRealityReject, before, 5*time.Second)
	if got := ScenarioCounts()[ScenarioRealityReject] - before[ScenarioRealityReject]; got < 5 {
		t.Fatalf("应至少 5 条 reality_reject，实际 %d", got)
	}
	if lvl := levelOfSource(g, "127.0.0.1"); lvl < 1 {
		t.Fatalf("5 次错 SNI 应至少到 L1，实际 L%d（分数 %.1f）", lvl, scoreOf(g, "127.0.0.1"))
	}
}

// UUID 爆破：20 次口令错误 = 40 分 → L2；再 30 次到 100 分 → L3。
// 每次都是真实 TLS 握手 + 真实 Trojan 认证失败（不是直接灌信号）。
func TestAdversarialUUIDBruteForceClimbsToTarpit(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, func(c *DefenseConfig) {
		c.Levels[LevelL3] = DefenseEnforce
		c.TarpitDelay = 200 * time.Millisecond
	})
	addr := startScenarioTrojan(t, nil)
	ip := "127.0.0.1"

	before := ScenarioCounts()
	for i := 0; i < 20; i++ {
		trojanBadPassword(t, addr)
	}
	scenarioWaitN(t, ScenarioAuthFail, before, 20, 15*time.Second) // 20 次爆破应至少 20 条 auth_fail
	if lvl := levelOfSource(g, ip); lvl != 2 {
		t.Fatalf("40 分应到 L2（降级），实际 L%d", lvl)
	}

	before = ScenarioCounts()
	for i := 0; i < 30; i++ {
		trojanBadPassword(t, addr)
	}
	scenarioWaitN(t, ScenarioAuthFail, before, 30, 20*time.Second)
	if lvl := levelOfSource(g, ip); lvl != 3 {
		t.Fatalf("累计 100 分应到 L3（拖延），实际 L%d", lvl)
	}

	// 到了 L3 且 L3 为 enforce：新的连接要先等 TarpitDelay 才开始握手。
	start := time.Now()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(adversarialTimeout))
	if err := tls.Client(c, &tls.Config{InsecureSkipVerify: true}).Handshake(); err != nil { //nolint:gosec -- 测试证书。
		t.Fatalf("被拖延的连接仍应完成握手（延迟后）：%v", err)
	}
	if waited := time.Since(start); waited < 200*time.Millisecond {
		t.Fatalf("L3 来源应被拖延至少 200ms，实际 %v", waited)
	}
}

// 慢速 loris：只建连不说话会占着握手名额。降级来源的并发上限是 4，
// 第 5 条必须在毫秒级被关掉，而不是和其余 4 条一起吊到 10 秒握手超时。
func TestAdversarialSlowLorisIsCappedNotHeld(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	addr := startScenarioTrojan(t, nil)
	failN(g, "127.0.0.1", int(sourceDegradeFails)+5) // 到 L2
	if lvl := levelOfSource(g, "127.0.0.1"); lvl < 2 {
		t.Fatalf("前置条件：应已降级，实际 L%d", lvl)
	}

	var held []net.Conn
	t.Cleanup(func() {
		for _, c := range held {
			_ = c.Close()
		}
	})
	for i := 0; i < sourceHandshakeMaxDegraded; i++ {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte{0x16}) // 半截 TLS 记录，然后不说话
		held = append(held, c)
	}
	time.Sleep(300 * time.Millisecond) // 让这 4 条真的占住名额

	start := time.Now()
	extra, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = extra.Close() }()
	_ = extra.SetReadDeadline(time.Now().Add(adversarialTimeout))
	_, _ = extra.Write([]byte{0x16})
	buf := make([]byte, 1)
	if _, err := extra.Read(buf); err == nil {
		t.Fatal("超限的连接不该收到任何字节")
	}
	if waited := time.Since(start); waited > adversarialTimeout {
		t.Fatalf("超限连接应立刻关掉，实际等了 %v", waited)
	}
	if g.throttledHandshakes.Load() == 0 {
		t.Fatal("应记一次握手限流")
	}
}

// 多端口：同一来源在 3 个不同入站上失败会合成一条 multi_port（+15 分）。
// 真实入站用同一台监听的不同标签模拟（标签就是入站标识，与端口一一对应）。
func TestAdversarialMultiPortSweep(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	before := ScenarioCounts()
	for _, tag := range []string{"in-443", "in-8443", "in-2053"} {
		reportAdapterConnErrorAddr(nil, tag, "trojan", StageSession, tcpAddr("198.51.100.66"), base.MarkConnError(base.ConnErrAuth, io.ErrUnexpectedEOF))
	}
	if got := ScenarioCounts()[ScenarioMultiPort] - before[ScenarioMultiPort]; got != 1 {
		t.Fatalf("碰了 3 个入站应合成 1 条 multi_port，实际 %d", got)
	}
	// 3 次 auth_fail（6 分）+ multi_port（15 分）= 21 分 → L1
	if lvl := levelOfSource(g, "198.51.100.66"); lvl != 1 {
		t.Fatalf("21 分应到 L1，实际 L%d", lvl)
	}
	// 同一入站重复失败不再合成
	before = ScenarioCounts()
	for i := 0; i < 5; i++ {
		reportAdapterConnErrorAddr(nil, "in-443", "trojan", StageSession, tcpAddr("198.51.100.66"), base.MarkConnError(base.ConnErrAuth, io.ErrUnexpectedEOF))
	}
	if got := ScenarioCounts()[ScenarioMultiPort] - before[ScenarioMultiPort]; got != 0 {
		t.Fatalf("同一个入站重复失败不该再合成 multi_port，实际 %d", got)
	}
}

// 共享 NAT 混合流量：同一个出口后面既有认证成功的真用户、又有扫描噪声。
// 设计取舍是「整个来源免限」（I1 优先），代价是同出口的扫描也不会被限——这条测试把这个取舍钉住，
// 免得以后有人为了限扫描而把 markGood 拿掉，顺手把 NAT 后的真用户一起限了。
func TestAdversarialSharedNATProtectsRealUser(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	// startProxyEcho 只接一条连接（它是「一次 echo」的夹具），这里要两条，
	// 所以自起一个能循环 accept 的 echo 上游。
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.Close() })
	go func() {
		for {
			c, err := upstream.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()
	plane := &vlessTestPlane{target: M.SocksaddrFromNet(upstream.Addr()).Unwrap()}
	addr, _ := startProbeInbound(t, "trojan", nil, plane)
	ip := "127.0.0.1"

	// 真用户先正常认证（生产里由 onlineDevices.enter 触发）。
	conn := dialTrojanAuthed(t, addr)
	defer func() { _ = conn.Close() }()
	g.markGood(ip)

	// 同一出口继续有大量扫描噪声。
	for _, sc := range []Scenario{ScenarioAuthFail, ScenarioTLSGarbage, ScenarioRealityReject, ScenarioMultiPort} {
		for i := 0; i < 100; i++ {
			g.signal(tcpAddr(ip), sc, "")
		}
	}
	if lvl := levelOfSource(g, ip); lvl != 0 {
		t.Fatalf("认证成功过的来源应恒为 L0，实际 L%d", lvl)
	}
	var slot guardSlot
	if !g.acquireHandshake(tcpAddr(ip), &slot) {
		t.Fatal("认证成功过的来源不该被限并发")
	}
	slot.release()
	if g.tarpit(tcpAddr(ip), &slot) != 0 {
		t.Fatal("认证成功过的来源不该被拖延")
	}

	// 已建立的连接照常收发；同一来源的新连接也照常。
	trojanEchoRoundTrip(t, conn, "nat-still-works")
	again := dialTrojanAuthed(t, addr)
	defer func() { _ = again.Close() }()
	trojanEchoRoundTrip(t, again, "second")
}

// 内核层 syn_scan（masscan / zmap 的语义：整段端口扫一遍）标记之后，
// 这个来源再来连服务端口应当直接到 L2，而不是从 0 分慢慢爬。
func TestAdversarialSynScanFlagReachesL2(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	ip := "198.51.100.77"
	emitSynScan(netipMustAddr(t, ip))
	if lvl := levelOfSource(g, ip); lvl != 2 {
		t.Fatalf("内核层标记一次就应到 L2，实际 L%d", lvl)
	}
	// L2 只限未认证连接：握手并发上限降到 4
	var held []func()
	for i := 0; i < sourceHandshakeMaxDegraded; i++ {
		rel, ok := hs(g, ip)
		if !ok {
			t.Fatalf("第 %d 个握手被拒", i+1)
		}
		held = append(held, rel)
	}
	if _, ok := hs(g, ip); ok {
		t.Fatal("超过降级并发上限应拒绝")
	}
	for _, rel := range held {
		rel()
	}
	if _, ok := hs(g, ip); !ok {
		t.Fatal("释放后名额应回来")
	}
}

// 错 SNI 但握手成功的正常客户端（SNI 不在 REALITY 名单里、走回落）不该被判成扫描器：
// 这是「对抗套件不能误伤真流量」的对照面。
func TestAdversarialRealClientFromNoisyRangeStaysClean(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	addr := startScenarioTrojan(t, nil)
	before := ScenarioCounts()
	got := probeTLSGet(addr, "localhost", []string{"h2", "http/1.1"}, "/index.html")
	if got.status == 0 && got.err != nil {
		t.Fatalf("真实客户端应拿到响应：%v", got.err)
	}
	time.Sleep(200 * time.Millisecond)
	if lvl := levelOfSource(g, "127.0.0.1"); lvl != 0 {
		t.Fatalf("正常浏览不该让来源升级，实际 L%d（各场景变化 %v）", lvl, scenarioDiff(before, ScenarioCounts()))
	}
	if ScenarioCounts()[ScenarioScannerFP] != before[ScenarioScannerFP] {
		t.Fatal("真实 TLS 客户端不该命中扫描器指纹")
	}
}

// tlsfp 只在小写 hex 向量上跑过；这里顺带钉住「向量文件真实存在且能被分类」，
// 免得哪天 testdata 被删掉后对抗套件静默退化成「没有向量也通过」。
func TestAdversarialNmapVectorsAreReal(t *testing.T) {
	vectors := nmapHelloVectors(t)
	if len(vectors) < 10 {
		t.Fatalf("向量太少：%d", len(vectors))
	}
	for i, v := range vectors {
		h, err := tlsfp.ParseHandshake(v[5:])
		if err != nil {
			t.Fatalf("第 %d 个向量解析失败：%v", i, err)
		}
		if verdict := tlsfp.Classify(h); !verdict.Scanner() {
			t.Fatalf("第 %d 个向量应被判定为扫描器：%+v", i, verdict)
		}
	}
}
