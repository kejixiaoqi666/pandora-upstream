package flesswire

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func connectAsymmetricFixture(t *testing.T, server *AsymmetricServer, claims DirectionClaims, offset uint64) net.Conn {
	t.Helper()
	left, right := directionTCPPair(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.ServePath(ctx, right) }()
	if err := connectDirection(ctx, left, ownerTicket(t, claims, time.Now()), offset); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return left
}

func TestAsymmetricServerOwnsPairedStreamAndRevocation(t *testing.T) {
	for _, first := range []byte{DirectionUp, DirectionDown} {
		t.Run(map[byte]string{DirectionUp: "up_first", DirectionDown: "down_first"}[first], func(t *testing.T) {
			claims := fixtureDirectionClaims()
			claims.Generation = 1
			claims.IssuedAt, claims.ExpiresAt = time.Now().Unix(), time.Now().Unix()+30
			var calls atomic.Int32
			server, err := NewAsymmetricServer(t.Context(), AsymmetricServerOptions{
				Scope:  claims.Scope,
				Lookup: func(id int64) (string, bool) { return "public-direction-fixture", id == claims.UserID },
				Handle: func(_ context.Context, id int64, conn net.Conn) {
					calls.Add(1)
					if id != claims.UserID {
						t.Error("用户身份改变")
					}
					_, _ = io.Copy(conn, conn)
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			var up, down net.Conn
			for _, direction := range []byte{first, 3 - first} {
				c := claims
				c.Direction, c.Nonce[0] = direction, direction
				conn := connectAsymmetricFixture(t, server, c, 0)
				if direction == DirectionUp {
					up = conn
				} else {
					down = conn
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			client := newDirectionStream(ctx, up, false, nil)
			defer client.Close()
			if err := client.attachDownlink(down, 1, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := client.Write([]byte("paired")); err != nil {
				t.Fatal(err)
			}
			var got [6]byte
			if _, err := io.ReadFull(client, got[:]); err != nil || string(got[:]) != "paired" {
				t.Fatal("配对回声失败：", err)
			}
			server.Revoke(claims.UserID)
			if _, err := client.Read(got[:]); err == nil {
				t.Fatal("撤销后仍可读取")
			}
			if calls.Load() != 1 {
				t.Fatalf("内层启动%d次", calls.Load())
			}
			if err := server.Close(); err != nil {
				t.Fatal(err)
			}
			server.owner.mu.Lock()
			live := len(server.owner.sessions)
			server.owner.mu.Unlock()
			if live != 0 {
				t.Fatal("关闭后遗留逻辑会话")
			}
		})
	}
}

func TestAsymmetricServerCloseInterruptsPendingHandshake(t *testing.T) {
	c := fixtureDirectionClaims()
	s, err := NewAsymmetricServer(t.Context(), AsymmetricServerOptions{Scope: c.Scope,
		Lookup: func(int64) (string, bool) { return "public-direction-fixture", true },
		Handle: func(context.Context, int64, net.Conn) { t.Error("未配对就启动处理") },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	left, right := net.Pipe()
	defer left.Close()
	done := make(chan error, 1)
	go func() { done <- s.ServePath(t.Context(), right) }()
	// 发一个字节使ServePath必定已经登记并进入读取。
	if _, err := left.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() { _ = s.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("关闭未打断未确认方向")
	}
	if err := <-done; err == nil {
		t.Fatal("未确认方向报告成功")
	}
}

type sourcedConn struct {
	net.Conn
	source net.Addr
}

func (c sourcedConn) RemoteAddr() net.Addr { return c.source }

// 协商名额按来源计：同一 /64 里的地址算一个来源，占满 16 个后再来的立即拒，别的来源照常进入协商。
// 原来全局 32 个拒新的，两个来源就能把所有人挡在准入之外。
func TestAsymmetricServerPendingPerSource(t *testing.T) {
	claims := fixtureDirectionClaims()
	server, err := NewAsymmetricServer(t.Context(), AsymmetricServerOptions{Scope: claims.Scope,
		Lookup: func(int64) (string, bool) { return "public-direction-fixture", true },
		Handle: func(_ context.Context, _ int64, conn net.Conn) { _ = conn.Close() }})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	serve := func(ip string) chan error {
		left, right := net.Pipe()
		t.Cleanup(func() { _ = left.Close(); _ = right.Close() })
		done := make(chan error, 1)
		go func() {
			done <- server.ServePath(t.Context(), sourcedConn{Conn: right, source: &net.TCPAddr{IP: net.ParseIP(ip), Port: 443}})
		}()
		return done
	}
	pending := func() int { server.mu.Lock(); defer server.mu.Unlock(); return len(server.pending) }
	for i := range asymmetricPendingPerSource {
		serve(fmt.Sprintf("2001:db8::%x", i+1))
	}
	for deadline := time.Now().Add(2 * time.Second); pending() != asymmetricPendingPerSource; {
		if time.Now().After(deadline) {
			t.Fatalf("协商中 %d 条", pending())
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case err := <-serve("2001:db8::ffff"):
		if err == nil {
			t.Fatal("同源超出名额仍被接受")
		}
	case <-time.After(time.Second):
		t.Fatal("同源超出名额没有立即拒")
	}
	other := serve("2001:db8:1::1")
	select {
	case err := <-other:
		t.Fatalf("别的来源被拒: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if pending() != asymmetricPendingPerSource+1 {
		t.Fatalf("协商中 %d 条", pending())
	}
}
