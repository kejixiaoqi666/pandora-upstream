package hysteria2

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
)

// UDP 那一路的连接认证时不读 fallbackAuthenticated：Start 之后 UDP 就在认证，ServeTCPFallback 稍后才写
// 这个字段（这里另起协程照样写一次），读了就是数据竞争（-race 下报）。两处访问之间没有套接字读写，
// race 检测器看得到这一对没有先后关系的读写。
func TestFallbackCallbackNotReadByUDPSessions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listener, err := quic.ListenAddr("127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{testCertificate(t)},
		MinVersion: tls.VersionTLS13, NextProtos: []string{"h3"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan *quic.Conn, 1)
	go func() {
		if conn, err := listener.Accept(ctx); err == nil {
			accepted <- conn
		}
	}()
	client, err := quic.DialAddr(ctx, listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h3"}}, nil) //nolint:gosec // 测试自签
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(0, "")
	var server *quic.Conn
	select {
	case server = <-accepted:
	case <-ctx.Done():
		t.Fatal("等不到服务端连接")
	}
	defer server.CloseWithError(0, "")
	if _, ok := server.RemoteAddr().(*net.UDPAddr); !ok {
		t.Fatalf("对端地址应是 UDP：%T", server.RemoteAddr())
	}
	svc := &Service[string]{}
	session := &serverSession[string]{Service: svc, quicConn: server}
	called := make(chan struct{}, 1)
	wrote := make(chan struct{})
	go func() {
		defer close(wrote)
		svc.fallbackAuthenticated = func(net.Addr, string) { called <- struct{}{} }
	}()
	session.notifyFallbackAuthenticated("user")
	<-wrote
	session.notifyFallbackAuthenticated("user")
	select {
	case <-called:
		t.Fatal("UDP 那一路的连接调了 tcp-fallback 的认证回调")
	default:
	}
}
