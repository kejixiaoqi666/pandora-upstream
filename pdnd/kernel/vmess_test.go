package kernel

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	"github.com/google/uuid"
	vmessref "github.com/sagernet/sing-vmess"
	M "github.com/sagernet/sing/common/metadata"
)

func TestVMessKDFMatchesReference(t *testing.T) {
	key := []byte("0123456789abcdef")
	got := vmessKDF(key, "VMess Header AEAD Key", []byte("auth-id"), []byte("nonce"))
	want := vmessref.KDF(key, "VMess Header AEAD Key", []byte("auth-id"), []byte("nonce"))
	if string(got) != string(want) {
		t.Fatalf("KDF mismatch: got %x want %x", got, want)
	}
}

func TestVMessReplayCache(t *testing.T) {
	a := &vmessAdapter{}
	var id [16]byte
	if !a.acceptAuthID(id) {
		t.Fatal("first auth id was rejected")
	}
	if a.acceptAuthID(id) {
		t.Fatal("replayed auth id was accepted")
	}
}

func TestVMessNativeNoneLoopback(t *testing.T) {
	runVMessNativeLoopback(t, "none")
}

func TestVMessNativeAES128Loopback(t *testing.T) {
	runVMessNativeLoopback(t, "aes-128-gcm")
}

func TestVMessNativeChaChaLoopback(t *testing.T) {
	runVMessNativeLoopback(t, "chacha20-poly1305")
}

type vmessUDPTestPlane struct {
	testPlaneRecorder
}

func (p *vmessUDPTestPlane) DialTCP(_ context.Context, _ route.Meta, destination M.Socksaddr) (net.Conn, error) {
	p.recordDial(destination)
	return nil, io.ErrUnexpectedEOF
}

func (p *vmessUDPTestPlane) ListenUDP(_ context.Context, meta route.Meta, destination M.Socksaddr) (net.PacketConn, error) {
	p.recordListen(destination)
	p.recordListenSource(meta.SourceIP)
	return net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
}

func TestVMessNativeUDPNoneLoopback(t *testing.T) {
	runVMessNativeUDPLoopback(t, "none")
}

func TestVMessNativeUDPAES128Loopback(t *testing.T) {
	runVMessNativeUDPLoopback(t, "aes-128-gcm")
}

func TestVMessNativeUDPChaChaLoopback(t *testing.T) {
	runVMessNativeUDPLoopback(t, "chacha20-poly1305")
}

func TestVMessNativeMuxUDPLoopback(t *testing.T) {
	upstream, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	// 回包比请求长 len(replyPrefix)：上下行记的字节数不同，记反、记成请求长度都分得出来。
	const replyPrefix = "ok:"
	go func() {
		buf := make([]byte, 2048)
		for i := 0; i < 2; i++ {
			n, addr, readErr := upstream.ReadFromUDP(buf)
			if readErr != nil {
				return
			}
			_, _ = upstream.WriteToUDP(append([]byte(replyPrefix), buf[:n]...), addr)
		}
	}()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()
	id := uuid.New()
	a := &vmessAdapter{users: make(map[string]vmessUser), active: make(map[net.Conn]struct{})}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "vmess", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"security": "aes-128-gcm"}}}
	if err := a.AddUsers([]core.User{{ID: 93, UUID: id.String()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plane := &vmessUDPTestPlane{}
	if err := a.Start(ctx, spec, AdapterHooks{DataPlane: plane}); err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	raw, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	client, err := vmessref.NewClient(id.String(), "aes-128-gcm", 0)
	if err != nil {
		t.Fatal(err)
	}
	packetConn, err := client.DialXUDPPacketConn(raw, M.ParseSocksaddrHostPort("127.0.0.1", uint16(upstream.LocalAddr().(*net.UDPAddr).Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer packetConn.Close()
	_ = packetConn.SetDeadline(time.Now().Add(4 * time.Second))
	destination := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: upstream.LocalAddr().(*net.UDPAddr).Port}
	var sent, received int64
	for _, payload := range [][]byte{[]byte("native-vmess-mux"), []byte("native-vmess-mux-2")} {
		sent += int64(len(payload))
		received += int64(len(replyPrefix) + len(payload))
		if _, err := packetConn.WriteTo(payload, destination); err != nil {
			t.Fatal(err)
		}
		response := make([]byte, 2048)
		n, _, err := packetConn.ReadFrom(response)
		if err != nil {
			t.Fatal(err)
		}
		if string(response[:n]) != replyPrefix+string(payload) {
			t.Fatalf("response=%q", response[:n])
		}
	}
	// 子流的路由元数据要带外层连接的来源，否则访问留证记成 invalid IP、被面板拒收。
	assertListenSources(t, &plane.testPlaneRecorder, "127.0.0.1")
	// mux 里的 UDP 按负载计费：上行是两个请求的字节，下行是两个回包的字节（原先这条路径一字节都不记）。
	exact := func(tr []core.UserTraffic) bool {
		return len(tr) == 1 && tr[0].ID == 93 && tr[0].Upload == sent && tr[0].Download == received
	}
	if traffic := waitTraffic(t, a.SnapshotTraffic, exact); !exact(traffic) {
		t.Fatalf("mux UDP 流量 %+v，期望上行 %d 下行 %d", traffic, sent, received)
	}
}

// vmessFailWritePlane 给的上游 socket 一写就失败。
type vmessFailWritePlane struct{ vmessUDPTestPlane }

func (p *vmessFailWritePlane) ListenUDP(ctx context.Context, meta route.Meta, destination M.Socksaddr) (net.PacketConn, error) {
	pc, err := p.vmessUDPTestPlane.ListenUDP(ctx, meta, destination)
	if err != nil {
		return nil, err
	}
	return failWritePacketConn{pc}, nil
}

type failWritePacketConn struct{ net.PacketConn }

func (failWritePacketConn) WriteTo([]byte, net.Addr) (int, error) {
	return 0, errors.New("用例：上游写失败")
}

// 写上游失败的包不计费：上下行都是 0。
func TestVMessNativeMuxUDPFailedWriteNotCounted(t *testing.T) {
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()
	id := uuid.New()
	a := &vmessAdapter{users: make(map[string]vmessUser), active: make(map[net.Conn]struct{})}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "vmess", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"security": "aes-128-gcm"}}}
	if err := a.AddUsers([]core.User{{ID: 95, UUID: id.String()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.Start(ctx, spec, AdapterHooks{DataPlane: &vmessFailWritePlane{}}); err != nil {
		t.Fatal(err)
	}
	raw, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	client, err := vmessref.NewClient(id.String(), "aes-128-gcm", 0)
	if err != nil {
		t.Fatal(err)
	}
	destination := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53}
	packetConn, err := client.DialXUDPPacketConn(raw, M.SocksaddrFromNet(destination))
	if err != nil {
		t.Fatal(err)
	}
	defer packetConn.Close()
	if _, err := packetConn.WriteTo([]byte("lost-upstream-write"), destination); err != nil {
		t.Fatal(err)
	}
	_ = packetConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _, err := packetConn.ReadFrom(make([]byte, 2048)); err == nil {
		t.Fatalf("上游写失败却收到了 %d 字节回包", n)
	}
	// Close 等完在途的 mux 子流，之后的快照就是最终值。
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if traffic, err := a.SnapshotTraffic(); err != nil || len(traffic) != 0 {
		t.Fatalf("写上游失败的包记了流量：%+v err=%v", traffic, err)
	}
}

func runVMessNativeUDPLoopback(t *testing.T, security string) {
	upstream, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	go func() {
		buf := make([]byte, 2048)
		n, addr, e := upstream.ReadFromUDP(buf)
		if e == nil {
			_, _ = upstream.WriteToUDP(buf[:n], addr)
		}
	}()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()
	id := uuid.New()
	a := &vmessAdapter{users: make(map[string]vmessUser), active: make(map[net.Conn]struct{})}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "vmess", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"security": security}}}
	if err := a.AddUsers([]core.User{{ID: 92, UUID: id.String()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.Start(ctx, spec, AdapterHooks{DataPlane: &vmessUDPTestPlane{}}); err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	raw, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	client, err := vmessref.NewClient(id.String(), security, 0)
	if err != nil {
		t.Fatal(err)
	}
	packetConn, err := client.DialPacketConn(raw, M.ParseSocksaddrHostPort("127.0.0.1", uint16(upstream.LocalAddr().(*net.UDPAddr).Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer packetConn.Close()
	_ = packetConn.SetDeadline(time.Now().Add(4 * time.Second))
	destination := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: upstream.LocalAddr().(*net.UDPAddr).Port}
	if _, err := packetConn.WriteTo([]byte("native-vmess-udp"), destination); err != nil {
		t.Fatal(err)
	}
	response := make([]byte, 2048)
	n, _, err := packetConn.ReadFrom(response)
	if err != nil {
		t.Fatal(err)
	}
	if string(response[:n]) != "native-vmess-udp" {
		t.Fatalf("response=%q", response[:n])
	}
	// 上下行各在自己的 goroutine 里写完才计量，回包到客户端时下行可能还没记上；
	// SnapshotTraffic 取走即清零，所以按用户累加多次快照，直到两个方向都出现。
	sum := map[int64]core.UserTraffic{}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		traffic, err := a.SnapshotTraffic()
		if err != nil {
			t.Fatal(err)
		}
		for _, tr := range traffic {
			acc := sum[tr.ID]
			acc.ID, acc.Upload, acc.Download = tr.ID, acc.Upload+tr.Upload, acc.Download+tr.Download
			sum[tr.ID] = acc
		}
		if got := sum[92]; got.Upload != 0 && got.Download != 0 {
			break
		}
	}
	if got := sum[92]; len(sum) != 1 || got.Upload == 0 || got.Download == 0 {
		t.Fatalf("traffic=%+v", sum)
	}
}

func runVMessNativeLoopback(t *testing.T, security string) {
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	upDone := make(chan struct{})
	go func() {
		defer close(upDone)
		conn, e := upstream.Accept()
		if e != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()
	id := uuid.New()
	a := &vmessAdapter{users: make(map[string]vmessUser), active: make(map[net.Conn]struct{})}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "vmess", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"security": security}}}
	if err := a.Validate(spec); err != nil {
		t.Fatal(err)
	}
	if err := a.AddUsers([]core.User{{ID: 91, UUID: id.String()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plane := &vlessTestPlane{target: M.SocksaddrFromNet(upstream.Addr().(*net.TCPAddr)).Unwrap()}
	if err := a.Start(ctx, spec, AdapterHooks{DataPlane: plane}); err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	raw, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	client, err := vmessref.NewClient(id.String(), security, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := client.DialConn(raw, M.ParseSocksaddrHostPort("127.0.0.1", uint16(upstream.Addr().(*net.TCPAddr).Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := conn.Write([]byte("native-vmess")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("native-vmess"))
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != "native-vmess" {
		t.Fatalf("echo=%q", got)
	}
	// 客户端请求头里写的是 upstream 的真实地址，解析结果必须和它一致。
	assertDialedTarget(t, plane, upstream.Addr().String())
	_ = a.Close()
	select {
	case <-upDone:
	case <-time.After(time.Second):
	}
	traffic, err := a.SnapshotTraffic()
	if err != nil {
		t.Fatal(err)
	}
	if len(traffic) != 1 || traffic[0].ID != 91 || traffic[0].Upload == 0 || traffic[0].Download == 0 {
		t.Fatalf("traffic=%+v", traffic)
	}
}

func itoa(v int) string {
	const digits = "0123456789"
	if v == 0 {
		return "0"
	}
	b := make([]byte, 0, 6)
	for v > 0 {
		b = append([]byte{digits[v%10]}, b...)
		v /= 10
	}
	return string(b)
}

// BenchmarkVMessMuxUDPRoundTrip 量 VMess mux（XUDP）里一个 UDP 包的往返：客户端发、服务端开上游转发、
// 回显、写回客户端。服务端每个包新开一个上游 socket，计流量是每包两次 addTraffic。
func BenchmarkVMessMuxUDPRoundTrip(b *testing.B) {
	upstream, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		b.Fatal(err)
	}
	defer upstream.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, readErr := upstream.ReadFromUDP(buf)
			if readErr != nil {
				return
			}
			_, _ = upstream.WriteToUDP(buf[:n], addr)
		}
	}()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	port := reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()
	id := uuid.New()
	a := &vmessAdapter{users: make(map[string]vmessUser), active: make(map[net.Conn]struct{})}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "vmess", Listen: "127.0.0.1", Port: port, Raw: map[string]any{"security": "aes-128-gcm"}}}
	if err := a.AddUsers([]core.User{{ID: 94, UUID: id.String()}}); err != nil {
		b.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.Start(ctx, spec, AdapterHooks{DataPlane: &vmessUDPTestPlane{}}); err != nil {
		b.Fatal(err)
	}
	defer a.Close()
	raw, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", itoa(port)))
	if err != nil {
		b.Fatal(err)
	}
	client, err := vmessref.NewClient(id.String(), "aes-128-gcm", 0)
	if err != nil {
		b.Fatal(err)
	}
	upPort := upstream.LocalAddr().(*net.UDPAddr).Port
	packetConn, err := client.DialXUDPPacketConn(raw, M.ParseSocksaddrHostPort("127.0.0.1", uint16(upPort)))
	if err != nil {
		b.Fatal(err)
	}
	defer packetConn.Close()
	destination := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: upPort}
	payload := make([]byte, 512)
	response := make([]byte, 2048)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = packetConn.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := packetConn.WriteTo(payload, destination); err != nil {
			b.Fatal(err)
		}
		if _, _, err := packetConn.ReadFrom(response); err != nil {
			b.Fatal(err)
		}
	}
}
