package flesswire

import (
	"context"
	"net"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

func TestClientConcurrentCloseWaitsForDialCleanup(t *testing.T) {
	opened := make(chan struct{})
	unwinding := make(chan struct{})
	release := make(chan struct{})
	client, err := NewClient(t.Context(), ClientOptions{Password: "public-password-fixture", Carrier: "direct", Dial: func(ctx context.Context) (net.Conn, error) {
		close(opened)
		<-ctx.Done()
		close(unwinding)
		<-release
		return nil, ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	dialDone := make(chan struct{})
	go func() {
		_, _ = client.DialTCP(t.Context(), M.ParseSocksaddr("target.example.test:443"))
		close(dialDone)
	}()
	<-opened
	first := make(chan struct{})
	go func() { _ = client.Close(); close(first) }()
	<-unwinding
	second := make(chan struct{})
	go func() { _ = client.Close(); close(second) }()
	select {
	case <-second:
		t.Error("并发 Close 在拨号清理结束之前返回")
	case <-time.After(30 * time.Millisecond):
	}
	// 收尾放在 defer，保证失败也先放开拨号，再等待所有调用者退出。
	defer func() {
		close(release)
		for _, done := range []chan struct{}{first, second, dialDone} {
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("关闭后任务未退出")
			}
		}
	}()
}

// 已完成外层拨号但卡在 AnyTLS 认证写入时，连接尚未进入 pool，Close 也必须能打断。
func TestClientCloseInterruptsAuthenticationWrite(t *testing.T) {
	opened := make(chan struct{})
	left, right := net.Pipe()
	defer right.Close()
	defer left.Close()
	client, err := NewClient(t.Context(), ClientOptions{Password: "public-fixture", Carrier: "direct", Dial: func(context.Context) (net.Conn, error) {
		close(opened)
		return left, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	dialDone := make(chan error, 1)
	go func() {
		_, err := client.DialTCP(t.Context(), M.ParseSocksaddr("target.example.test:443"))
		dialDone <- err
	}()
	<-opened
	closed := make(chan struct{})
	go func() { _ = client.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		_ = left.Close()
		<-closed
		t.Fatal("关闭不能打断未入池连接的认证写入")
	}
	if err := <-dialDone; err == nil {
		t.Fatal("关闭后拨号仍成功")
	}
}
