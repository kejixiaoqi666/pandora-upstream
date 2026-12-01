package kernel

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestNodeBandwidthMbps(t *testing.T) {
	for _, tc := range []struct {
		raw  any
		want int
	}{
		{raw: nil, want: 0},
		{raw: float64(300), want: 300},
		{raw: 300, want: 300},
		{raw: float64(0), want: 0},
		{raw: float64(-1), want: 0},
		{raw: 1.5, want: 0},
		{raw: float64(nodeBandwidthMaxMbps), want: nodeBandwidthMaxMbps},
		{raw: float64(nodeBandwidthMaxMbps + 1), want: 0},
		{raw: "300", want: 0},
		// gRPC 下发的文档按 UseNumber 解码（node/server_config.go），线上走的是这一种
		{raw: json.Number("132"), want: 132},
		{raw: json.Number("1.5"), want: 0},
		{raw: json.Number("0"), want: 0},
		{raw: json.Number("100001"), want: 0},
	} {
		cfg := &core.InboundConfig{Raw: map[string]any{}}
		if tc.raw != nil {
			cfg.Raw["bandwidth_limit_mbps"] = tc.raw
		}
		if got := nodeBandwidthMbps(cfg); got != tc.want {
			t.Errorf("%#v：得到 %d，期望 %d", tc.raw, got, tc.want)
		}
	}
	if nodeBandwidthMbps(nil) != 0 || newNodeBandwidth(nil) != nil {
		t.Fatal("没有配置应当不限")
	}
}

// 不限时原样返回：没配总带宽的入站连接不多包一层（splice、批量收发都不受影响）。
func TestNodeBandwidthNilPassThrough(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if limitTCP(a, nil) != a {
		t.Fatal("不限时 TCP 应原样返回")
	}
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if limitUDP(pc, nil) != pc {
		t.Fatal("不限时 UDP 应原样返回")
	}
}

// drainedBandwidth 建一个 1 Mbps（125000 B/s）的桶、欠着 1 秒的量：TCP 要一次睡约 1 秒才取得到，
// 不被叫醒就打断不了（守改截止时间、关连接时的唤醒）。
func drainedBandwidth() *nodeBandwidth {
	b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("1")}})
	b.tokens = -b.rate
	return b
}

// 等令牌的 TCP 读写能被截止时间、改截止时间、关连接、关入站打断，不睡完欠账。
func TestNodeBandwidthWaitInterrupted(t *testing.T) {
	const size = 125_000 // 桶空时约要等 1 秒
	write := func(c, peer net.Conn) error {
		go func() { _, _ = io.Copy(io.Discard, peer) }()
		_, err := c.Write(make([]byte, size))
		return err
	}
	read := func(c, peer net.Conn) error {
		go func() { _, _ = peer.Write(make([]byte, size)) }()
		n, err := c.Read(make([]byte, size))
		if n != 0 {
			t.Errorf("被打断的这次 Read 交出了 %d 字节，应返回 0、数据留到下次", n)
		}
		return err
	}
	past := time.Unix(1, 0)
	for _, tc := range []struct {
		name      string
		before    func(c net.Conn)
		op        func(c, peer net.Conn) error
		interrupt func(c net.Conn, b *nodeBandwidth)
		want      error
	}{
		{name: "写截止时间", before: func(c net.Conn) { _ = c.SetWriteDeadline(time.Now().Add(20 * time.Millisecond)) }, op: write, want: os.ErrDeadlineExceeded},
		{name: "写时改截止时间", op: write, interrupt: func(c net.Conn, _ *nodeBandwidth) { _ = c.SetWriteDeadline(past) }, want: os.ErrDeadlineExceeded},
		{name: "写时关连接", op: write, interrupt: func(c net.Conn, _ *nodeBandwidth) { _ = c.Close() }, want: net.ErrClosed},
		{name: "写时关入站", op: write, interrupt: func(_ net.Conn, b *nodeBandwidth) { b.close() }, want: net.ErrClosed},
		{name: "读时改截止时间", op: read, interrupt: func(c net.Conn, _ *nodeBandwidth) { _ = c.SetReadDeadline(past) }, want: os.ErrDeadlineExceeded},
		{name: "读时设整体截止时间", op: read, interrupt: func(c net.Conn, _ *nodeBandwidth) { _ = c.SetDeadline(past) }, want: os.ErrDeadlineExceeded},
		{name: "读时关连接", op: read, interrupt: func(c net.Conn, _ *nodeBandwidth) { _ = c.Close() }, want: net.ErrClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, peer := net.Pipe()
			defer raw.Close()
			defer peer.Close()
			b := drainedBandwidth()
			c := limitTCP(raw, b)
			if tc.before != nil {
				tc.before(c)
			}
			start := time.Now()
			done := make(chan error, 1)
			go func() { done <- tc.op(c, peer) }()
			if tc.interrupt != nil {
				time.Sleep(40 * time.Millisecond)
				tc.interrupt(c, b)
			}
			select {
			case err := <-done:
				if !errors.Is(err, tc.want) {
					t.Fatalf("得到 %v，期望 %v", err, tc.want)
				}
				if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
					t.Fatalf("用了 %v 才返回，没有被打断", elapsed)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("等令牌没有被打断")
			}
		})
	}
}

// UDP 从不等令牌：桶空、欠到上限后照样立刻返回（超额的包丢掉、返回 0），不会卡住 SS 共用的读循环。
func TestNodeBandwidthPacketConnNeverBlocks(t *testing.T) {
	b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("1")}})
	for i := 0; b.allowPacket(1000); i++ { // 欠到上限（16 KiB），约 130 ms 还清
		if i > 100 { // 容量加欠账约 33 个包
			t.Fatal("UDP 欠账没有上限")
		}
	}
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	raw, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	conn := limitUDP(raw, b)
	defer conn.Close()
	start := time.Now()
	for range 200 { // 200 KB：远超欠账额度
		if n, err := conn.WriteTo(make([]byte, 1000), server.LocalAddr()); err != nil || n != 0 {
			t.Fatalf("超额丢包应返回 0 且不报错（丢的不计费）：n=%d err=%v", n, err)
		}
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("UDP 写等了令牌：%v", elapsed)
	}
	// 欠着账时下行的包同样丢，ReadFrom 接着等下一个包，到截止时间返回超时而不是等令牌。
	if _, err := server.WriteTo(make([]byte, 1000), raw.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if n, _, err := conn.ReadFrom(make([]byte, 2000)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("欠账超额时下行包应丢弃：n=%d err=%v", n, err)
	}
	// 欠账还清后照常收发，地址照常带回。
	time.Sleep(300 * time.Millisecond)
	if _, err := server.WriteTo([]byte("pong"), raw.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 2000)
	n, addr, err := conn.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "pong" || addr.String() != server.LocalAddr().String() {
		t.Fatalf("回包 %q 来自 %v，err=%v", buf[:n], addr, err)
	}
}

// bandwidthEcho 用 dial 开 conns 条连接，同时各回显 payload 字节，返回全部收完用的时间。
func bandwidthEcho(t *testing.T, conns, payload int, dial func() (net.Conn, error)) time.Duration {
	t.Helper()
	opened := make([]net.Conn, 0, conns)
	for range conns {
		conn, err := dial()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
		opened = append(opened, conn)
	}
	start := time.Now()
	done := make(chan error, conns)
	for _, conn := range opened {
		go func() { _, _ = conn.Write(make([]byte, payload)) }()
		go func() {
			_, err := io.ReadFull(conn, make([]byte, payload))
			done <- err
		}()
	}
	for range conns {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	return time.Since(start)
}

// bandwidthEchoWant 是 8 Mbps（1e6 B/s）下 conns 条连接各回显 payload 的理论用时：
// 上下行都过桶，共 2·conns·payload 字节，开头满桶（50 ms 的量）不用等。
func bandwidthEchoWant(conns, payload int) time.Duration {
	const rate, burst = 1_000_000, 50_000
	return time.Duration(float64(2*conns*payload-burst) / rate * float64(time.Second))
}

// 经真实 NativeCore.ApplyInbound 装的 Trojan 入站：配了总带宽（json.Number，即 gRPC 下发后的形态），
// 两条连接的上下行合计受同一个桶约束（每连接一个桶时用时减半）；没配时同样的流量不受限。
func TestNodeBandwidthSharedAcrossConnections(t *testing.T) {
	if testing.Short() {
		t.Skip("限速测试需要真实等待")
	}
	const conns, payload = 2, 512 << 10
	run := func(t *testing.T, raw map[string]any) time.Duration {
		t.Helper()
		upstream := startLifecycleEcho(t, false)
		p := lifecycleProto{name: "trojan", raw: raw, dial: dialLifecycleTrojan}
		user := core.User{ID: 7001, UUID: "bandwidth-trojan"}
		_, port, _ := startLifecycleCore(t, p, []core.User{user})
		return bandwidthEcho(t, conns, payload, func() (net.Conn, error) { return p.dial(port, user, upstream.addr()) })
	}
	if elapsed := run(t, map[string]any{}); elapsed > time.Second {
		t.Fatalf("没配总带宽时不应受限：两条连接各回显 %d 字节用了 %v", payload, elapsed)
	}
	elapsed := run(t, map[string]any{"bandwidth_limit_mbps": json.Number("8")})
	want := bandwidthEchoWant(conns, payload)
	if elapsed < want*8/10 || elapsed > want*3 {
		t.Fatalf("总带宽没按全部连接的上下行合计生效：用了 %v，期望约 %v", elapsed, want)
	}
}

// 改配置起新入站失败、回滚恢复旧入站时，恢复出来的入站照样限速。
func TestNodeBandwidthSurvivesRestore(t *testing.T) {
	if testing.Short() {
		t.Skip("限速测试需要真实等待")
	}
	upstream := startLifecycleEcho(t, false)
	raw := map[string]any{"bandwidth_limit_mbps": json.Number("8")}
	user := core.User{ID: 7002, UUID: "bandwidth-restore"}
	c, port, tag := startLifecycleCore(t, lifecycleProto{name: "trojan", raw: raw}, []core.User{user})
	occupied, err := net.Listen("tcp", "127.0.0.1:0") // 新端口被占着：Start 时 bind 失败，走 restoreInbound
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	bad := &core.InboundConfig{Tag: tag, Protocol: "trojan", Listen: "127.0.0.1", Port: occupied.Addr().(*net.TCPAddr).Port, Raw: raw}
	var applyErr *core.ConfigApplyError
	if err := c.ApplyInbound(bad, lifecycleAllowLoopback()); !errors.As(err, &applyErr) || !applyErr.PreviousPreserved {
		t.Fatalf("新端口被占应失败并恢复旧入站，得到 %v", err)
	}
	if err := c.AddUsers(tag, []core.User{user}); err != nil {
		t.Fatal(err)
	}
	const payload = 512 << 10
	elapsed := bandwidthEcho(t, 1, payload, func() (net.Conn, error) { return dialLifecycleTrojan(port, user, upstream.addr()) })
	if want := bandwidthEchoWant(1, payload); elapsed < want*8/10 {
		t.Fatalf("恢复出来的入站没有限速：用了 %v，期望约 %v", elapsed, want)
	}
}

// 入站在限速压满时关掉：在等令牌的上游读写随连接关闭醒来，删入站不卡到关闭超时（adapterCloseTimeout）。
func TestNodeBandwidthDelInboundNotStuck(t *testing.T) {
	upstream := startLifecycleEcho(t, false)
	raw := map[string]any{"bandwidth_limit_mbps": json.Number("1")}
	user := core.User{ID: 7003, UUID: "bandwidth-close"}
	c, port, tag := startLifecycleCore(t, lifecycleProto{name: "trojan", raw: raw}, []core.User{user})
	for range 16 {
		conn, err := dialLifecycleTrojan(port, user, upstream.addr())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		go func() {
			buf := make([]byte, 64<<10)
			for {
				if _, err := conn.Write(buf); err != nil {
					return
				}
			}
		}()
		go func() { _, _ = io.Copy(io.Discard, conn) }()
	}
	time.Sleep(500 * time.Millisecond) // 桶早已取空，各条连接都在等令牌
	start := time.Now()
	if err := c.DelInbound(tag); err != nil {
		t.Fatalf("删入站：%v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("删入站用了 %v，被等令牌的读写拖住", elapsed)
	}
}

// readHookConn 在底层每次 Read 之后调 after（模拟读完立刻被设了截止时间、被关）。
type readHookConn struct {
	net.Conn
	after func()
}

func (c *readHookConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.after()
	return n, err
}

// 等额度时被打断的 Read 不交出数据：32 条连接各读一次，底层一读完就把截止时间设成现在。交出的字节不超过
// 桶里原有的、一个 step 与这段时间的回填（改前被打断照样交出全部读到的，32 × 32 KiB）。
func TestNodeBandwidthCanceledReadsStayInBudget(t *testing.T) {
	b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("1")}})
	const conns, size = 32, 32 << 10
	start := time.Now()
	delivered := 0
	for range conns {
		raw, peer := net.Pipe()
		defer raw.Close()
		defer peer.Close()
		go func() { _, _ = peer.Write(make([]byte, size)) }()
		var c net.Conn
		c = limitTCP(&readHookConn{Conn: raw, after: func() { _ = c.SetReadDeadline(time.Now()) }}, b)
		n, _ := c.Read(make([]byte, size))
		delivered += n
	}
	limit := b.burst + float64(b.step) + b.rate*time.Since(start).Seconds()
	t.Logf("交出 %d 字节，上界 %.0f", delivered, limit)
	if float64(delivered) > limit {
		t.Fatalf("被打断的读交出了 %d 字节，超过额度上界 %.0f", delivered, limit)
	}
}

// 被打断的 Read 返回 0 与错误，读到的数据留在连接里，之后的 Read 按顺序交出，不丢不重复，EOF 跟在最后。
// 每次 Read 换一个缓冲长度：留着的数据比缓冲长时分几次交出，每次都要往前移（不移就会重复交出同一段）。
func TestNodeBandwidthCanceledReadDeliveredLater(t *testing.T) {
	b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("1")}})
	raw, peer := net.Pipe()
	defer raw.Close()
	want := make([]byte, 40_000)
	for i := range want {
		want[i] = byte(i * 7)
	}
	go func() {
		_, _ = peer.Write(want)
		_ = peer.Close()
	}()
	c := limitTCP(raw, b)
	var got []byte
	buf := make([]byte, 8192)
	sizes := []int{8192, 100, 3000, 1, 4096, 777}
	timeouts := 0
	for i, deadline := 0, time.Now().Add(5*time.Second); time.Now().Before(deadline); i++ {
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Millisecond))
		n, err := c.Read(buf[:sizes[i%len(sizes)]])
		got = append(got, buf[:n]...)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			if n != 0 {
				t.Fatalf("被打断的 Read 交出了 %d 字节", n)
			}
			timeouts++
			continue
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if timeouts == 0 {
		t.Fatal("一次都没被打断，用例不成立")
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("交出 %d 字节，期望 %d 字节且逐字节一致", len(got), len(want))
	}
}

// 一次写得多的连接不被写得少的挤掉：8 Mbps，16 条每次写 1460 字节、1 条每次写 12500 字节，2 秒。
// 改前取额度要求余额够整块，写得少的总在余额刚回到几 KB 时先取走，写得多的只剩前者的约 1/3。
func TestNodeBandwidthLargeWritesNotStarved(t *testing.T) {
	if testing.Short() {
		t.Skip("限速测试需要真实等待")
	}
	b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("8")}})
	const smalls, small, large = 16, 1460, 12500
	var counts [smalls + 1]atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range smalls + 1 {
		size := small
		if i == smalls {
			size = large
		}
		raw, peer := net.Pipe()
		defer raw.Close()
		defer peer.Close()
		go func() { _, _ = io.Copy(io.Discard, peer) }()
		c := limitTCP(raw, b)
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, size)
			for {
				select {
				case <-stop:
					return
				default:
				}
				n, err := c.Write(buf)
				counts[i].Add(int64(n))
				if err != nil {
					return
				}
			}
		}()
	}
	start := time.Now()
	time.Sleep(2 * time.Second)
	elapsed := time.Since(start)
	var got [smalls + 1]int64
	var total int64
	for i := range counts {
		got[i] = counts[i].Load()
		total += got[i]
	}
	close(stop)
	wg.Wait()
	mbps := func(n int64) float64 { return float64(n) * 8 / elapsed.Seconds() / 1e6 }
	smallAvg := (total - got[smalls]) / smalls
	t.Logf("写得少的平均 %.3f Mbps，写得多的 %.3f Mbps，合计 %.2f Mbps", mbps(smallAvg), mbps(got[smalls]), mbps(total))
	if limit := b.rate*elapsed.Seconds() + b.burst + float64(b.step); float64(total) > limit {
		t.Fatalf("合计 %d 字节超过上界 %.0f", total, limit)
	}
	if got[smalls] < smallAvg*8/10 {
		t.Fatalf("写得多的连接被挤掉：%.3f Mbps，写得少的平均 %.3f Mbps", mbps(got[smalls]), mbps(smallAvg))
	}
}
