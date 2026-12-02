package kernel

import (
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	M "github.com/sagernet/sing/common/metadata"
)

// onlineDevices.enter 就是认证成功信号：登记后，该来源的降级对它免限。
func TestOnlineDevicesEnterMarksSourceGood(t *testing.T) {
	g, _ := newTestGuard(t)
	ip := "198.51.100.77"
	failN(g, ip, 100)
	if _, ok := fb(g, ip); !ok {
		t.Fatal("第一条回落应放行")
	}
	var d onlineDevices
	d.enter(core.User{ID: 1, DeviceLimit: 1}, ip)
	for i := 0; i < 20; i++ {
		rel, ok := fb(g, ip)
		if !ok {
			t.Fatalf("认证成功之后回落第 %d 条仍被限", i)
		}
		defer rel()
	}
}

type addrConn struct {
	net.Conn
	addr net.Addr
}

func (c addrConn) RemoteAddr() net.Addr { return c.addr }

// 握手入口：L2 来源超过并发上限返回 errSourceThrottled；成功的握手不留条目；握手失败本身不计分
// （信号由适配器经漏斗上报）。
func TestWithHandshakeDeadlineUsesSourceGuard(t *testing.T) {
	g, _ := newTestGuard(t)
	ip := "203.0.113.99"
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	conn := addrConn{Conn: a, addr: tcpAddr(ip)}
	if err := withHandshakeDeadline(conn, time.Second, func() error { return nil }); err != nil {
		t.Fatalf("成功的握手返回 %v", err)
	}
	if entryOf(g, ip) != nil {
		t.Fatal("成功的握手不该留下条目")
	}
	_ = withHandshakeDeadline(conn, time.Second, func() error { return net.ErrClosed })
	if entryOf(g, ip) != nil {
		t.Fatal("握手入口自己不记信号，失败应由漏斗上报")
	}
	failN(g, ip, 40)
	hold := make(chan struct{})
	var wg sync.WaitGroup
	started := make(chan struct{}, sourceHandshakeMaxDegraded)
	for i := 0; i < sourceHandshakeMaxDegraded; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = withHandshakeDeadline(conn, time.Minute, func() error {
				started <- struct{}{}
				<-hold
				return nil
			})
		}()
	}
	for i := 0; i < sourceHandshakeMaxDegraded; i++ {
		<-started
	}
	if err := withHandshakeDeadline(conn, time.Second, func() error { return nil }); err != errSourceThrottled {
		t.Fatalf("L2 来源第 5 条握手应返回 errSourceThrottled，实际 %v", err)
	}
	close(hold)
	wg.Wait()
}

// L3 enforce：握手入口真的先拖延；认证成功过的来源不拖延。
func TestWithHandshakeDeadlineTarpitsL3(t *testing.T) {
	g, _ := newTestGuard(t, func(c *DefenseConfig) {
		c.Levels[LevelL3] = DefenseEnforce
		c.TarpitDelay = 300 * time.Millisecond
	})
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	scan := addrConn{Conn: a, addr: tcpAddr("203.0.113.101")}
	failN(g, "203.0.113.101", 150)
	start := time.Now()
	if err := withHandshakeDeadline(scan, time.Second, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el < 280*time.Millisecond {
		t.Fatalf("L3 来源应被拖延约 300ms，实际 %v", el)
	}
	if g.tarpitTotal.Load() != 0 {
		t.Fatal("拖延名额应已归还")
	}
	user := addrConn{Conn: a, addr: tcpAddr("203.0.113.102")}
	failN(g, "203.0.113.102", 150)
	g.markGood("203.0.113.102")
	start = time.Now()
	if err := withHandshakeDeadline(user, time.Second, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > 100*time.Millisecond {
		t.Fatalf("认证成功过的来源不该被拖延，实际 %v", el)
	}
}

// 真 Trojan 入站：扫描器把来源刷到降级后，认证正确的真用户照常连通（降级不限已认证连接），
// 且一旦认证成功，同来源的探测又回到正常回落。信号经适配器的连接错误漏斗产生。
func TestSourceGuardTrojanScannerDoesNotBlockRealUser(t *testing.T) {
	newTestGuard(t)
	upstream, target := startProxyEcho(t)
	defer upstream.Close()
	plane := &vlessTestPlane{target: M.SocksaddrFromNet(target.(*net.TCPAddr)).Unwrap()}
	addr, _ := startProbeInbound(t, "trojan", nil, plane)

	answered, refused := 0, 0
	for i := 0; i < int(sourceDegradeFails)+40; i++ {
		got := probeTLSGet(addr, "localhost", []string{"http/1.1"}, "/")
		if got.status == http.StatusNotFound {
			answered++
		} else {
			refused++
		}
	}
	if refused == 0 {
		t.Fatalf("扫描器刷了 %d 次仍全部得到回落应答，来源没有被降级", answered)
	}
	if answered < 10 {
		t.Fatalf("降级线之前探测应得到正常回落应答，只有 %d 次", answered)
	}

	conn, _, err := dialTrojanTLSClient(addr, "real", []string{"h2", "http/1.1"})
	if err != nil {
		t.Fatalf("降级来源上的真用户握手失败：%v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	header := []byte(trojanPasswordProof("probe-test-user") + "\r\n")
	header = append(header, 1, 1, 127, 0, 0, 1, 1, 187, '\r', '\n')
	payload := []byte("real-user-through-degraded-source")
	if _, err := conn.Write(append(header, payload...)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != string(payload) {
		t.Fatalf("真用户 echo=%q err=%v", got, err)
	}
	for i := 0; i < 5; i++ {
		if r := probeTLSGet(addr, "localhost", []string{"http/1.1"}, "/"); r.status != http.StatusNotFound {
			t.Fatalf("认证成功后探测第 %d 次没有得到回落应答：%s", i, r.summary())
		}
	}
}

// REALITY 监听器：L2 来源同时握手的连接数压到 4，第 5 条被直接关掉；释放后恢复。
func TestSourceGuardRealityHandshakeCap(t *testing.T) {
	g, _ := newTestGuard(t)
	failN(g, "127.0.0.1", int(sourceDegradeFails)+10)

	dest := startProbeDest(t)
	priv := make([]byte, 32)
	if _, err := rand.Read(priv); err != nil {
		t.Fatal(err)
	}
	ln := startRealityProbeListener(t, dest, priv)

	var held []net.Conn
	for i := 0; i < sourceHandshakeMaxDegraded; i++ {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	t.Cleanup(func() {
		for _, c := range held {
			_ = c.Close()
		}
	})
	deadline := time.Now().Add(2 * time.Second)
	for {
		n := 0
		k := keyOf("127.0.0.1")
		s := g.shard(k)
		s.mu.Lock()
		if e := s.entries[k]; e != nil {
			n = e.hs
		}
		s.mu.Unlock()
		if n == sourceHandshakeMaxDegraded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("握手中的连接数 %d，期望 %d", n, sourceHandshakeMaxDegraded)
		}
		time.Sleep(10 * time.Millisecond)
	}
	extra, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer extra.Close()
	_ = extra.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := extra.Read(make([]byte, 1)); err == nil || isTimeoutErr(err) {
		t.Fatalf("第 5 条握手应被服务端直接关掉，实际 err=%v", err)
	}
	_ = held[0].Close()
	held = held[1:]
	time.Sleep(200 * time.Millisecond)
	again, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	_ = again.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if _, err := again.Read(make([]byte, 1)); !isTimeoutErr(err) {
		t.Fatalf("释放名额后新连接应能进入握手（读超时），实际 err=%v", err)
	}
}

// REALITY 监听器：L3 来源的探测先被固定拖延、之后照常被转给 dest；认证成功过的同一地址不拖延（I1）。
func TestSourceGuardRealityTarpit(t *testing.T) {
	const delay = 600 * time.Millisecond
	g, _ := newTestGuard(t, func(c *DefenseConfig) {
		c.Levels[LevelL3] = DefenseEnforce
		c.TarpitDelay = delay
	})
	failN(g, "127.0.0.1", 150)

	dest := startProbeDest(t)
	priv := make([]byte, 32)
	if _, err := rand.Read(priv); err != nil {
		t.Fatal(err)
	}
	ln := startRealityProbeListener(t, dest, priv)

	firstReply := func() time.Duration {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		start := time.Now()
		_, _ = c.Write([]byte("GET / HTTP/1.1\r\nHost: dest.example.com\r\n\r\n"))
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, err := c.Read(make([]byte, 1))
		if n == 0 && isTimeoutErr(err) {
			t.Fatal("5 秒内 dest 没有任何响应")
		}
		return time.Since(start)
	}

	if d := firstReply(); d < delay-50*time.Millisecond {
		t.Fatalf("L3 来源的探测应被拖延至少 %v，实际 %v 就有了响应", delay, d)
	}
	if g.tarpitted.Load() == 0 {
		t.Fatal("拖延计数没有增加")
	}
	g.markGood("127.0.0.1")
	if d := firstReply(); d >= delay/2 {
		t.Fatalf("认证成功过的来源不该被拖延，实际 %v", d)
	}
	deadline := time.Now().Add(2 * time.Second)
	for g.tarpitTotal.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("拖延名额没有归还：%d", g.tarpitTotal.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
