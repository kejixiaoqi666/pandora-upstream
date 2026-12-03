package flesswire

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"testing"
	"time"
)

func TestOwnerRelayRejectsUntrustedEndpoint(t *testing.T) {
	for _, mode := range []string{"server_pin", "client_pin", "server_ca", "client_ca", "name", "scope"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			claims := fixtureDirectionClaims()
			owner, err := NewAsymmetricServer(ctx, AsymmetricServerOptions{Scope: claims.Scope,
				Lookup: func(int64) (string, bool) { t.Error("未经验证的中继触达用户表"); return "", false },
				Handle: func(context.Context, int64, net.Conn) { t.Error("未经验证的中继启动处理者") }})
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			serverSecurity, clientSecurity := relaySecurityFixture(t)
			scope := claims.Scope
			switch mode {
			case "server_pin":
				clientSecurity.PeerPins = [][32]byte{{1}}
			case "client_pin":
				serverSecurity.PeerPins = [][32]byte{{1}}
			case "server_ca":
				clientSecurity.PeerCA = x509.NewCertPool()
			case "client_ca":
				serverSecurity.PeerCA = x509.NewCertPool()
			case "name":
				clientSecurity.ServerName = "other.example.test"
			case "scope":
				scope[0] ^= 1
			}
			server, err := NewOwnerRelay(ctx, owner, serverSecurity)
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			left, right := directionTCPPair(t)
			done := make(chan error, 1)
			go func() { done <- server.ServeConn(ctx, right, OwnerRelayHooks{}) }()
			cfg, err := relayTLSConfig(clientSecurity, false)
			if err != nil {
				t.Fatal(err)
			}
			conn := tls.Client(left, cfg)
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			if conn.HandshakeContext(ctx) == nil {
				if err := writeRelayHeader(conn, scope, &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 23456}); err == nil {
					// 发送完整有效方向请求，防止只因客户端等到超时再关闭而假装认证拒绝。
					claims.Direction, claims.Generation = DirectionUp, 1
					claims.IssuedAt, claims.ExpiresAt = time.Now().Unix(), time.Now().Unix()+30
					if err := connectDirection(ctx, conn, ownerTicket(t, claims, time.Now()), 0); err == nil {
						t.Error("错误中继仍接受方向请求")
					}
				}
			}
			select {
			case err := <-done:
				if err == nil || ctx.Err() != nil {
					t.Fatalf("错误安全参数未及时拒绝：%v", err)
				}
			case <-time.After(500 * time.Millisecond):
				_ = left.Close()
				t.Fatalf("错误中继只等到客户端关闭，没有主动拒绝（关闭后返回 %v）", <-done)
			}
			_ = left.Close()
			owner.owner.mu.Lock()
			live := len(owner.owner.sessions)
			owner.owner.mu.Unlock()
			if live != 0 {
				t.Fatal("错误中继留下配对状态")
			}
		})
	}
}

func TestRelayHeaderRoundTripAndMalformed(t *testing.T) {
	scope := fixtureDirectionClaims().Scope
	for _, source := range []string{"192.0.2.1:12345", "[2001:db8::1]:443"} {
		var encoded bytes.Buffer
		addr, err := net.ResolveTCPAddr("tcp", source)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeRelayHeader(&encoded, scope, addr); err != nil {
			t.Fatal(err)
		}
		wire := bytes.Clone(encoded.Bytes())
		got, err := readRelayHeader(&encoded, scope)
		if err != nil || got.String() != source {
			t.Fatalf("来源=%v/%v", got, err)
		}
		for _, offset := range []int{0, 1, 2, 3, 4, 19, 36, 37, 38, 43} {
			bad := bytes.Clone(wire)
			if offset == 36 || offset == 37 {
				bad[36], bad[37] = 0, 0
			} else {
				bad[offset] ^= 0x80
			}
			if _, err := readRelayHeader(bytes.NewReader(bad), scope); err == nil {
				t.Fatalf("非法前言位置%d被接受", offset)
			}
		}
		for cut := range len(wire) {
			if _, err := readRelayHeader(io.LimitReader(bytes.NewReader(wire), int64(cut)), scope); err == nil {
				t.Fatal("截断前言被接受")
			}
		}
	}
}

func TestOwnerRelayCloseInterruptsHandshake(t *testing.T) {
	claims := fixtureDirectionClaims()
	owner, err := NewAsymmetricServer(t.Context(), AsymmetricServerOptions{Scope: claims.Scope,
		Lookup: func(int64) (string, bool) { return "", false }, Handle: func(context.Context, int64, net.Conn) { t.Error("未认证中继启动会话") }})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	security, _ := relaySecurityFixture(t)
	server, err := NewOwnerRelay(t.Context(), owner, security)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	left, right := net.Pipe()
	defer left.Close()
	done := make(chan error, 1)
	go func() { done <- server.ServeConn(t.Context(), right, OwnerRelayHooks{}) }()
	if _, err := left.Write([]byte{22}); err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() { _ = server.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("关闭未中断中继握手")
	}
	if err := <-done; err == nil {
		t.Fatal("未完成握手报告成功")
	}
}
