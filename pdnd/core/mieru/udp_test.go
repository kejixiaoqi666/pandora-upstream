package mieru

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/core/counter"
	"github.com/aegispanel/nodeagent/route"
	apicommon "github.com/enfein/mieru/v3/apis/common"
	"github.com/enfein/mieru/v3/apis/model"
	M "github.com/sagernet/sing/common/metadata"
)

func TestAddUsersRejectsInvalidBatchAtomically(t *testing.T) {
	in := New("test", 0, "tcp", slog.Default())
	if err := in.AddUsers([]core.User{{ID: 1, UUID: "valid"}, {ID: 2, UUID: "  "}}); err == nil {
		t.Fatal("mieru accepted a batch containing a blank identity")
	}
	if got := in.users.Count(); got != 0 {
		t.Fatalf("mieru partially published invalid batch: count=%d", got)
	}
}

type routedUDPTestTransport struct{}

func (routedUDPTestTransport) DialTCP(context.Context, route.Meta, M.Socksaddr) (net.Conn, error) {
	return nil, io.ErrUnexpectedEOF
}

func (routedUDPTestTransport) ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error) {
	return net.ListenPacket("udp4", "127.0.0.1:0")
}

func TestNativeMieruUDPRoutedPacketLoop(t *testing.T) {
	echo, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, readErr := echo.ReadFrom(buf)
			if readErr != nil {
				return
			}
			_, _ = echo.WriteTo(buf[:n], addr)
		}
	}()

	server, client := net.Pipe()
	defer client.Close()
	finished := make(chan error, 1)
	go func() {
		finished <- (&Inbound{}).runNativeUDPLoop(context.Background(), server, routedUDPTestTransport{}, core.User{}, &counter.UserStats{})
	}()

	clientTunnel := apicommon.NewPacketOverStreamTunnel(client)
	dst := echo.LocalAddr().(*net.UDPAddr)
	packet := make([]byte, 0, 3+1+4+2+5)
	packet = append(packet, 0, 0, 0, 1)
	packet = append(packet, dst.IP.To4()...)
	port := make([]byte, 2)
	binary.BigEndian.PutUint16(port, uint16(dst.Port))
	packet = append(packet, port...)
	packet = append(packet, []byte("hello")...)
	if _, err := clientTunnel.Write(packet); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	n, err := clientTunnel.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if n < 3+1+4+2 || !bytes.HasSuffix(buf[:n], []byte("hello")) {
		t.Fatalf("unexpected routed UDP response %x", buf[:n])
	}
	client.Close()
	select {
	case err := <-finished:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("客户端关闭后 UDP 循环应以 EOF 结束，实际 %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("native Mieru UDP loop did not stop")
	}
}

// 没注入 Transport：拒绝转发并报 ErrNoTransport，不直接拨号。
func TestHandleTCPWithoutTransportRejects(t *testing.T) {
	in := New("test", 0, "tcp", slog.New(slog.NewTextHandler(io.Discard, nil)))
	var got error
	in.SetConnErrorHandler(func(_ net.Addr, err error) { got = err })
	server, client := net.Pipe()
	defer client.Close()
	defer server.Close()
	var req model.Request
	if err := req.DstAddr.From("203.0.113.10:7"); err != nil { // TEST-NET-3，虚构目标
		t.Fatal(err)
	}
	in.handleTCP(context.Background(), server, &req, core.User{}, &counter.UserStats{})
	if !errors.Is(got, ErrNoTransport) {
		t.Fatalf("没注入 Transport 时应报 ErrNoTransport，得到 %v", got)
	}
}

// 没注入 Transport：UDP associate 同样拒绝并报 ErrNoTransport。
func TestHandleUDPWithoutTransportRejects(t *testing.T) {
	in := New("test", 0, "tcp", slog.New(slog.NewTextHandler(io.Discard, nil)))
	var got error
	in.SetConnErrorHandler(func(_ net.Addr, err error) { got = err })
	server, client := net.Pipe()
	defer client.Close()
	defer server.Close()
	in.handleUDP(context.Background(), server, core.User{}, &counter.UserStats{})
	if !errors.Is(got, ErrNoTransport) {
		t.Fatalf("没注入 Transport 时应报 ErrNoTransport，得到 %v", got)
	}
}

// 记下连接元数据的数据面：验证用户 ID 与别名账号的编号随连接进入路由。
type metaCaptureTransport struct{ metas chan route.Meta }

func (c metaCaptureTransport) DialTCP(_ context.Context, m route.Meta, _ M.Socksaddr) (net.Conn, error) {
	c.metas <- m
	return nil, io.ErrUnexpectedEOF
}

func (c metaCaptureTransport) ListenUDP(_ context.Context, m route.Meta, _ M.Socksaddr) (net.PacketConn, error) {
	c.metas <- m
	return net.ListenPacket("udp4", "127.0.0.1:0")
}

func TestUserAndChainCodeReachRouteMeta(t *testing.T) {
	in := New("test", 0, "tcp", slog.New(slog.NewTextHandler(io.Discard, nil)))
	tr := metaCaptureTransport{metas: make(chan route.Meta, 2)}
	in.SetTransport(tr)

	server, client := net.Pipe()
	defer client.Close()
	defer server.Close()
	var req model.Request
	if err := req.DstAddr.From("203.0.113.10:7"); err != nil {
		t.Fatal(err)
	}
	in.handleTCP(context.Background(), server, &req, core.User{ID: 41, ChainCode: 7}, &counter.UserStats{})
	if m := <-tr.metas; m.UserID != 41 || m.ChainCode != 7 {
		t.Fatalf("TCP 元数据应带用户 41、编号 7：%+v", m)
	}

	udpServer, udpClient := net.Pipe()
	defer udpClient.Close()
	done := make(chan struct{})
	go func() {
		_ = in.runNativeUDPLoop(context.Background(), udpServer, tr, core.User{ID: 42, ChainCode: 9}, &counter.UserStats{})
		close(done)
	}()
	tunnel := apicommon.NewPacketOverStreamTunnel(udpClient)
	pkt := []byte{0, 0, 0, 1, 127, 0, 0, 1, 0x1f, 0x90, 'x'}
	if _, err := tunnel.Write(pkt); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-tr.metas:
		if m.UserID != 42 || m.ChainCode != 9 {
			t.Fatalf("UDP 元数据应带用户 42、编号 9：%+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("没有建 UDP 目标")
	}
	udpClient.Close()
	<-done
}
