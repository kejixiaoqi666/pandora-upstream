package flesswire

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestEntryRelayCloseInterruptsDialAndHandshake(t *testing.T) {
	for _, stage := range []string{"dial", "handshake"} {
		t.Run(stage, func(t *testing.T) {
			_, security := relaySecurityFixture(t)
			started := make(chan struct{})
			left, right := net.Pipe()
			defer right.Close()
			entry, err := NewEntryRelay(t.Context(), EntryRelayOptions{Scope: fixtureDirectionClaims().Scope, Security: security,
				Dial: func(ctx context.Context) (net.Conn, error) {
					close(started)
					if stage == "dial" {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return left, nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			defer entry.Close()
			source, remote := net.Pipe()
			defer remote.Close()
			done := make(chan error, 1)
			go func() { done <- entry.Forward(t.Context(), source, nil) }()
			<-started
			if stage == "handshake" {
				var b [1]byte
				_ = right.SetReadDeadline(time.Now().Add(time.Second))
				if _, err := right.Read(b[:]); err != nil {
					t.Fatal(err)
				}
			}
			closed := make(chan struct{})
			go func() { _ = entry.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("入口关闭未中断拨号或握手")
			}
			if err := <-done; err == nil {
				t.Fatal("未建立链路报告成功")
			}
			entry.mu.Lock()
			live := len(entry.active)
			entry.mu.Unlock()
			if live != 0 {
				t.Fatal("关闭后仍登记中继")
			}
		})
	}
}

func TestOwnerRelayCloseWithUnreadTLSAlert(t *testing.T) {
	owner, err := NewAsymmetricServer(t.Context(), AsymmetricServerOptions{Scope: fixtureDirectionClaims().Scope,
		Lookup: func(int64) (string, bool) { return "", false },
		Handle: func(context.Context, int64, net.Conn) { t.Error("未认证启动处理者") }})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	security, clientSecurity := relaySecurityFixture(t)
	relay, err := NewOwnerRelay(t.Context(), owner, security)
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	cfg, err := relayTLSConfig(clientSecurity, false)
	if err != nil {
		t.Fatal(err)
	}
	client, server := tls.Client(left, cfg), tls.Server(right, relay.tls)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.HandshakeContext(ctx) }()
	if err := client.HandshakeContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	conn := &ownerRelayConn{Conn: server, owner: relay}
	relay.active[conn] = struct{}{}
	closed := make(chan struct{})
	go func() { _ = relay.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(200 * time.Millisecond):
		_ = right.Close()
		<-closed
		t.Fatal("空闲中继关闭等待对端读取TLS close_notify")
	}
}

func TestOwnerRelayCloseInterruptsTLSWrite(t *testing.T) {
	owner, err := NewAsymmetricServer(t.Context(), AsymmetricServerOptions{Scope: fixtureDirectionClaims().Scope,
		Lookup: func(int64) (string, bool) { return "", false },
		Handle: func(context.Context, int64, net.Conn) { t.Error("未认证启动处理者") }})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	security, _ := relaySecurityFixture(t)
	relay, err := NewOwnerRelay(t.Context(), owner, security)
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	left, right := net.Pipe()
	defer left.Close()
	conn := &ownerRelayConn{Conn: tls.Server(right, relay.tls), owner: relay}
	relay.active[conn] = struct{}{}
	// 服务端正阻塞在TLS握手写入时，Close不能先等close_notify占用的写锁。
	done := make(chan error, 1)
	go func() { _, err := conn.Write([]byte("pending")); done <- err }()
	closed := make(chan struct{})
	go func() { _ = relay.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		_ = right.Close()
		<-closed
		t.Fatal("中继关闭被TLS写锁阻塞")
	}
	// 写端先看到 tls.Conn 已关（net.ErrClosed）还是底层 pipe 已关（io.ErrClosedPipe）取决于调度，两者都是「连接已关」
	if err := <-done; !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("中继关闭后挂起的写应以连接已关结束，实际 %v", err)
	}
}
