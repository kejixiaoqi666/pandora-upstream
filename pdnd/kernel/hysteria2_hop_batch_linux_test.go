//go:build linux

package kernel

import (
	"context"
	"net"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"golang.org/x/net/ipv4"
)

// hopBatchAPI 是 quic-go 走 recvmmsg 批量收与 GSO 合包发所认的方法集（sys_conn.go 的
// OOBCapablePacketConn 加 sys_conn_oob.go 的 batchConn）。
type hopBatchAPI interface {
	net.PacketConn
	ReadMsgUDP(b, oob []byte) (n, oobn, flags int, addr *net.UDPAddr, err error)
	WriteMsgUDP(b, oob []byte, addr *net.UDPAddr) (n, oobn int, err error)
	SyscallConn() (syscall.RawConn, error)
	SetReadBuffer(int) error
	SetWriteBuffer(int) error
	ReadBatch([]ipv4.Message, int) (int, error)
}

func listenLoopbackUDP(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// 聚合连接在主端口与每个额外端口上批量收包：经 SyscallConn 开的 IP_RECVTOS 作用到每个
// socket（每包都带 OOB），回包从收包的那个端口发出。
func TestHysteria2HopReadBatchAcrossPorts(t *testing.T) {
	socks := []*net.UDPConn{listenLoopbackUDP(t), listenLoopbackUDP(t), listenLoopbackUDP(t)}
	hop := newHysteria2HopPacketConn(socks[0], []net.PacketConn{socks[1], socks[2]})
	defer hop.Close()
	bc, ok := hop.(hopBatchAPI)
	if !ok {
		t.Fatalf("hop 聚合连接 %T 没有批量收发方法，quic-go 只能逐包收发", hop)
	}
	raw, err := bc.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	// 与 quic-go newConn 一样经 Control 开 ECN 接收。
	var serr error
	if err := raw.Control(func(fd uintptr) {
		if e := syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_RECVTOS, 1); e != nil {
			serr = e
		}
	}); err != nil || serr != nil {
		t.Fatalf("Control: %v %v", err, serr)
	}
	// 每个端口一个客户端：回包选路按「客户端地址 → 最近收包端口」，不同客户端互不覆盖。
	clients := make([]*net.UDPConn, len(socks))
	for i, s := range socks {
		clients[i] = listenLoopbackUDP(t)
		if _, err := clients[i].WriteToUDP([]byte{byte(i)}, s.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
	}
	ms := make([]ipv4.Message, 8)
	for i := range ms {
		ms[i].Buffers = [][]byte{make([]byte, 1500)}
		ms[i].OOB = make([]byte, 128)
	}
	_ = bc.SetReadDeadline(time.Now().Add(2 * time.Second))
	seen := make(map[byte]bool)
	for len(seen) < len(socks) {
		n, err := bc.ReadBatch(ms, 0)
		if err != nil {
			t.Fatalf("ReadBatch 收到 %d/%d 个端口的包后失败: %v", len(seen), len(socks), err)
		}
		if n == 0 {
			t.Fatal("ReadBatch 返回 0 个包且无错误（quic-go 会当成空包）")
		}
		for _, m := range ms[:n] {
			if m.N != 1 || int(m.Buffers[0][0]) >= len(socks) {
				t.Fatalf("包内容不对: n=%d", m.N)
			}
			idx := m.Buffers[0][0]
			if m.NN == 0 {
				t.Fatalf("端口 %d 收到的包没有 OOB：IP_RECVTOS 没作用到这个 socket", idx)
			}
			seen[idx] = true
			if _, _, err := bc.WriteMsgUDP([]byte{idx}, nil, m.Addr.(*net.UDPAddr)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, c := range clients {
		buf := make([]byte, 8)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, from, err := c.ReadFromUDP(buf)
		if err != nil || n != 1 || int(buf[0]) != i {
			t.Fatalf("客户端 %d 回包: n=%d err=%v", i, n, err)
		}
		if from.Port != socks[i].LocalAddr().(*net.UDPAddr).Port {
			t.Fatalf("客户端 %d 的回包来自端口 %d，应来自收包端口 %d", i, from.Port, socks[i].LocalAddr().(*net.UDPAddr).Port)
		}
	}
}

func TestHysteria2HopBatchHandoff(t *testing.T) {
	listen := func() net.PacketConn {
		pc, err := handoff.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pc.Close() })
		return pc
	}
	main, extra := listen(), listen()
	hop := newHysteria2HopPacketConn(main, []net.PacketConn{extra})
	defer hop.Close()
	old, fresh := listenLoopbackUDP(t), listenLoopbackUDP(t)
	send := func(client *net.UDPConn, dst net.PacketConn, tag byte) {
		if _, err := client.WriteTo([]byte{tag}, dst.LocalAddr()); err != nil {
			t.Fatal(err)
		}
	}
	readOld := func(tag byte) {
		t.Helper()
		_ = hop.SetReadDeadline(time.Now().Add(2 * time.Second))
		var b [1]byte
		n, from, err := hop.ReadFrom(b[:])
		if err != nil || n != 1 || b[0] != tag || from.String() != old.LocalAddr().String() {
			t.Fatalf("父代应收到旧来源 %c，收到 %q from %v: %v", tag, b, from, err)
		}
	}
	send(old, main, 'A')
	readOld('A')
	tr, err := handoff.Export()
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Abort()
	// 保留两个转发接收端，不依赖导出顺序。
	var relays []net.Conn
	for i := 1; i < len(tr.Files); i += 2 {
		in, err := net.FileConn(tr.Files[i])
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		relays = append(relays, in)
	}
	if len(relays) != 2 {
		t.Fatalf("转发端数 %d", len(relays))
	}
	if err := tr.Commit(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tr.Finish(); err != nil {
			t.Error(err)
		}
	}()
	for _, dst := range []net.PacketConn{extra, main} {
		send(fresh, dst, 'N')
		send(old, dst, 'B')
		readOld('B')
	}
	for _, in := range relays {
		_ = in.SetReadDeadline(time.Now().Add(2 * time.Second))
		var b [512]byte
		n, err := in.Read(b[:])
		if err != nil || n == 0 || b[n-1] != 'N' {
			t.Fatalf("新来源未转发: %q %v", b[:n], err)
		}
	}
}

type hopSockOpts struct{ recvTOS, mtuDiscover, pktinfo, rcvbuf, sndbuf int }

func readHopSockOpts(t *testing.T, conn syscall.Conn) hopSockOpts {
	t.Helper()
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var o hopSockOpts
	var serr error
	get := func(fd, level, opt int) int {
		v, e := syscall.GetsockoptInt(fd, level, opt)
		if e != nil && serr == nil {
			serr = e
		}
		return v
	}
	if err := raw.Control(func(fd uintptr) {
		o.recvTOS = get(int(fd), syscall.IPPROTO_IP, syscall.IP_RECVTOS)
		o.mtuDiscover = get(int(fd), syscall.IPPROTO_IP, syscall.IP_MTU_DISCOVER)
		o.pktinfo = get(int(fd), syscall.IPPROTO_IP, syscall.IP_PKTINFO)
		o.rcvbuf = get(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
		o.sndbuf = get(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF)
	}); err != nil || serr != nil {
		t.Fatalf("getsockopt: %v %v", err, serr)
	}
	return o
}

// hopSocketsOf 取出 hy2 入站聚合连接下的全部 socket（主端口在前）。
func hopSocketsOf(t *testing.T, pc net.PacketConn) []hopSocket {
	t.Helper()
	c, ok := pc.(*hysteria2HopBatchConn)
	if !ok {
		t.Fatalf("hy2 跳跃入站的监听连接是 %T，不是批量聚合连接", pc)
	}
	return c.conns
}

// quic-go 只对 SyscallConn 给出的 fd 设 ECN 接收、DF（IP_MTU_DISCOVER）、packet-info
// 与收发缓冲；跳跃入站的每个额外端口都必须与主端口一致，开不开混淆都一样。
func TestHysteria2HopSocketOptionsOnEveryPort(t *testing.T) {
	cases := []struct {
		name, listen string
		obfs         bool
	}{
		{"plain", "127.0.0.1", false},
		{"salamander", "127.0.0.1", true},
		{"wildcard", "0.0.0.0", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			certPath, keyPath := testXHTTPServerCertFiles(t)
			port, hop1, hop2 := reservePort(t), reservePort(t), reservePort(t)
			raw := map[string]any{"cert_path": certPath, "key_path": keyPath, "network": "udp",
				"hop_ports": strconv.Itoa(hop1) + "," + strconv.Itoa(hop2)}
			if tc.obfs {
				raw["obfs"] = map[string]any{"type": "salamander", "password": "hop-obfs"}
			}
			spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Listen: tc.listen, Port: port, Raw: raw}}
			a, err := newHysteria2Adapter(spec)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err := a.Start(ctx, spec, AdapterHooks{DataPlane: &hysteriaEchoPlane{}}); err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			socks := hopSocketsOf(t, a.(*hysteria2Adapter).packet)
			if len(socks) != 3 {
				t.Fatalf("socket 数 %d，应为 3", len(socks))
			}
			want := readHopSockOpts(t, socks[0])
			if want.recvTOS != 1 {
				t.Fatalf("主端口 IP_RECVTOS=%d：quic-go 没把聚合连接当 UDP socket", want.recvTOS)
			}
			if tc.listen == "0.0.0.0" && want.pktinfo != 1 {
				t.Fatalf("通配地址的主端口 IP_PKTINFO=%d", want.pktinfo)
			}
			for i, s := range socks[1:] {
				if got := readHopSockOpts(t, s); got != want {
					t.Fatalf("额外端口 %d 的选项 %+v 与主端口 %+v 不一致", i+1, got, want)
				}
			}
		})
	}
}
