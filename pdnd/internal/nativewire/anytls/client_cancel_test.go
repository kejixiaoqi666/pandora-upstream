package anytls

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
)

func TestClientCancelInterruptsAuthenticationWrite(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	started := make(chan struct{})
	client, err := NewClient(t.Context(), ClientConfig{Password: "public-fixture", Logger: logger.NOP(), DialOut: func(context.Context) (net.Conn, error) {
		close(started)
		return left, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := client.CreateProxy(ctx, M.ParseSocksaddr("target.example.test:443")); done <- err }()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取消返回=%v", err)
		}
	case <-time.After(time.Second):
		_ = left.Close()
		<-done
		t.Fatal("取消不能打断认证写入")
	}
}
