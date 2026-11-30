package core

import (
	"io"
	"net"
	"testing"
	"time"
)

// floorConn 模拟自带重传、一次恢复就可能停顿超过进程收尾时间的承载（Fraw 的 SCTP）。
type floorConn struct {
	net.Conn
	floor time.Duration
}

func (c *floorConn) HalfCloseFloor() time.Duration { return c.floor }
func (c *floorConn) CloseWrite() error             { return c.Conn.(*net.TCPConn).CloseWrite() }

// 客户端半关闭后，下行停顿超过进程收尾时间、但没超过承载声明的下限：不能截断。
func TestRelayHalfCloseFloorKeepsStalledDirection(t *testing.T) {
	SetRelayTimeouts(0, 150*time.Millisecond)
	defer SetRelayTimeouts(DefaultRelayIdleTimeout, DefaultRelayHalfCloseTimeout)
	client, clientSide := tcpPair(t)
	upstreamSide, upstream := tcpPair(t)
	done := make(chan struct{})
	go func() {
		Relay(clientSide, &floorConn{Conn: upstreamSide, floor: 2 * time.Second}, RelayOptions{})
		close(done)
	}()
	_ = client.(*net.TCPConn).CloseWrite()
	if got, err := io.ReadAll(upstream); err != nil || len(got) != 0 {
		t.Fatalf("上游应只收到半关闭：%d 字节 err=%v", len(got), err)
	}
	time.Sleep(600 * time.Millisecond) // 重传恢复式的停顿：超过 150ms，不到 2 秒
	if _, err := upstream.Write([]byte("late")); err != nil {
		t.Fatalf("停顿后上游写入失败（转发已被收尾）：%v", err)
	}
	_ = upstream.(*net.TCPConn).CloseWrite()
	_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
	if back, err := io.ReadAll(client); err != nil || string(back) != "late" {
		t.Fatalf("客户端收到 %q err=%v：停顿中的下行被当成空闲截断", back, err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("两个方向都结束后 Relay 没有返回")
	}
}

// 下限只放宽收尾时间，不取消收尾：对端一直不说话照样回收。
func TestRelayHalfCloseFloorStillReclaims(t *testing.T) {
	SetRelayTimeouts(0, 100*time.Millisecond)
	defer SetRelayTimeouts(DefaultRelayIdleTimeout, DefaultRelayHalfCloseTimeout)
	client, clientSide := tcpPair(t)
	upstreamSide, _ := tcpPair(t)
	done := make(chan struct{})
	start := time.Now()
	go func() {
		Relay(clientSide, &floorConn{Conn: upstreamSide, floor: 400 * time.Millisecond}, RelayOptions{})
		close(done)
	}()
	_ = client.(*net.TCPConn).CloseWrite()
	select {
	case <-done:
		if elapsed := time.Since(start); elapsed < 350*time.Millisecond {
			t.Fatalf("%v 就收尾了，没按承载下限放宽", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("承载下限让单向收尾失效了")
	}
}
