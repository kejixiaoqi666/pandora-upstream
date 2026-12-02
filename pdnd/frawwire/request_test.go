package frawwire

import (
	"context"
	"io"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/internal/streamframe"
	"github.com/pion/transport/v5/stdnet"
	M "github.com/sagernet/sing/common/metadata"
)

func TestRequestZeroPortOnlyForUDPAssociation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		command     byte
		destination string
		valid       bool
	}{
		{"udp-association", CommandUDP, "0.0.0.0:0", true},
		{"udp-ipv6-association", CommandUDP, "[::]:0", true},
		{"tcp-zero", CommandTCP, "0.0.0.0:0", false},
		{"udp-domain-zero", CommandUDP, "example.test:0", false},
		{"udp-ip-zero", CommandUDP, "192.0.2.1:0", false},
		{"udp-wildcard-port", CommandUDP, "0.0.0.0:53", false},
		{"tcp-target", CommandTCP, "example.test:53", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			done := make(chan error, 1)
			go func() {
				err := streamframe.WriteAll(right, []byte{1, tc.command})
				if err == nil {
					err = M.SocksaddrSerializer.WriteAddrPort(right, M.ParseSocksaddr(tc.destination))
				}
				done <- err
			}()
			command, dest, err := ReadRequest(left)
			if (err == nil) != tc.valid {
				t.Fatalf("请求校验=%v", err)
			}
			if tc.valid && (command != tc.command || !dest.IsValid()) {
				t.Fatal("合法请求未保留命令/地址")
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPeerConfirmedRequestHalfClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	allow := func(ip net.IP) bool { return ip.IsLoopback() }
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		conn, err := target.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		body, err := io.ReadAll(conn)
		if err == nil {
			_, _ = conn.Write(append([]byte("reply:"), body...))
		}
	}()
	serverPeer, err := NewPeer(ctx, PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow, Handle: func(ctx context.Context, conn net.Conn) {
		command, dest, err := ReadRequest(conn)
		if err != nil || command != CommandTCP {
			return
		}
		upstream, err := (&net.Dialer{}).DialContext(ctx, "tcp", dest.String())
		if err != nil {
			_, _ = streamframe.Accept(conn, false)
			return
		}
		defer upstream.Close()
		stream, err := streamframe.Accept(conn, true)
		if err != nil {
			return
		}
		done := make(chan struct{})
		go func() { defer close(done); _, _ = io.Copy(upstream, stream); _ = upstream.(*net.TCPConn).CloseWrite() }()
		_, _ = io.Copy(stream, upstream)
		_ = stream.CloseWrite()
		<-done
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer serverPeer.Close()
	signal := httptest.NewTLSServer(NewSignalHandler(func(string) (string, bool) { return "public-password-fixture", true }, func(ctx context.Context, _, sdp string) (string, error) { return serverPeer.Answer(ctx, sdp) }))
	defer signal.Close()
	client, err := NewPeer(ctx, PeerOptions{Network: network, AllowIP: allow, AllowRemoteIP: allow})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	offer, err := client.Offer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := ExchangeSignal(ctx, signal.Client(), signal.URL, "public-user-fixture", "public-password-fixture", offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.ApplyAnswer(answer); err != nil {
		t.Fatal(err)
	}
	conn, err := client.DialTCP(ctx, M.ParseSocksaddr(target.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, "upload"); err != nil {
		t.Fatal(err)
	}
	if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(conn)
	if err != nil || string(body) != "reply:upload" {
		t.Fatalf("TCP FIN 后=%q err=%v", body, err)
	}
	// 已关闭的本地端口必须收到目标拒绝，不能把 DataChannel 打开当拨号成功。
	_ = target.Close()
	if conn, err := client.DialTCP(ctx, M.ParseSocksaddr(target.Addr().String())); err == nil {
		_ = conn.Close()
		t.Fatal("错误目标被确认成功")
	}
}
