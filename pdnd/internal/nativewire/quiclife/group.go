// Package quiclife 管理同一服务各监听器接到的 QUIC 连接。
package quiclife

import (
	"context"
	"sync"

	"github.com/sagernet/quic-go"
)

type Group struct {
	AcceptLoops sync.WaitGroup
	active      sync.Map
}

// Track 在 Accept 循环内登记。TUIC 的处理函数在启动子协程后就返回，
// 因此用连接本身的生命周期决定何时移除。
func (g *Group) Track(c *quic.Conn) {
	g.active.Store(c, struct{}{})
	context.AfterFunc(c.Context(), func() { g.active.Delete(c) })
}

// Close 放在关监听和关 transport 之间。先等最后一次 Accept 完成登记，
// 再同步发关闭帧；直接关 transport 会静默销毁连接，客户端仍会复用它。
func (g *Group) Close() error {
	g.AcceptLoops.Wait()
	g.active.Range(func(key, _ any) bool {
		_ = key.(*quic.Conn).CloseWithError(0, "")
		return true
	})
	return nil
}
