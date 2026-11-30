package session

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/internal/nativewire/anytls/padding"
	"github.com/sagernet/sing/common/atomic"
	"github.com/sagernet/sing/common/logger"
)

func TestClientCloseStopsIdleCleanupImmediately(t *testing.T) {
	var scheme atomic.TypedValue[*padding.PaddingFactory]
	client := NewClient(t.Context(), logger.NOP(), func(context.Context) (net.Conn, error) {
		t.Error("关闭空池不应该拨号")
		return nil, net.ErrClosed
	}, &scheme, 30*time.Second, 30*time.Second, 0)
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-client.idleDone:
	case <-time.After(time.Second):
		t.Fatal("Close 后空闲回收任务仍在睡眠")
	}
}
