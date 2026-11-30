package flesswire

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"time"
)

// OwnerRelay只接收受信入口交来的方向流；票据、用户撤销及计量仍由原owner拥有。
// 宿主提供专用内部listener，不能把本入口暴露成普通用户协议或复用面板节点证书。
type OwnerRelay struct {
	ctx    context.Context
	cancel context.CancelFunc
	owner  *AsymmetricServer
	tls    *tls.Config
	mu     sync.Mutex
	active map[*ownerRelayConn]struct{}
	closed bool
	wg     sync.WaitGroup
	once   sync.Once
}

func NewOwnerRelay(parent context.Context, owner *AsymmetricServer, security RelaySecurity) (*OwnerRelay, error) {
	if parent == nil || owner == nil || owner.ctx.Err() != nil {
		return nil, errRelay
	}
	cfg, err := relayTLSConfig(security, true)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	r := &OwnerRelay{ctx: ctx, cancel: cancel, owner: owner, tls: cfg, active: make(map[*ownerRelayConn]struct{})}
	go func() { <-ctx.Done(); _ = r.Close() }()
	return r, nil
}

// ServeConn成功后连接归owner；请求只控制认证阶段，不能随一次接客上下文结束而断流。
func (r *OwnerRelay) ServeConn(request context.Context, raw net.Conn) error {
	if raw == nil {
		return errRelay
	}
	if request == nil {
		_ = raw.Close()
		return errRelay
	}
	conn := &ownerRelayConn{Conn: tls.Server(raw, r.tls), owner: r}
	r.mu.Lock()
	if r.closed || len(r.active) >= 512 {
		r.mu.Unlock()
		_ = raw.Close()
		return errRelay
	}
	r.active[conn] = struct{}{}
	r.wg.Add(1)
	r.mu.Unlock()
	defer r.wg.Done()
	owned := false
	defer func() {
		if !owned {
			_ = conn.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(request, 10*time.Second)
	stopLife := context.AfterFunc(r.ctx, cancel)
	stopped := make(chan struct{})
	stopIO := context.AfterFunc(ctx, func() { _ = raw.Close(); close(stopped) })
	defer func() {
		if !stopIO() {
			<-stopped
		}
		stopLife()
		cancel()
	}()
	deadline, _ := ctx.Deadline()
	_ = raw.SetDeadline(deadline)
	if err := conn.Conn.(*tls.Conn).HandshakeContext(ctx); err != nil {
		return errRelay
	}
	source, err := readRelayHeader(conn, r.owner.owner.scope)
	if err != nil {
		return errRelay
	}
	if err := r.owner.ServePath(ctx, &relaySourceConn{Conn: conn, source: source}); err != nil {
		return errRelay
	}
	owned = true
	return nil
}

func (r *OwnerRelay) Close() error {
	r.once.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.cancel()
		active := make([]*ownerRelayConn, 0, len(r.active))
		for conn := range r.active {
			active = append(active, conn)
		}
		r.mu.Unlock()
		for _, conn := range active {
			_ = conn.Close()
		}
	})
	r.wg.Wait()
	return nil
}

type ownerRelayConn struct {
	net.Conn
	owner *OwnerRelay
	once  sync.Once
}

func (c *ownerRelayConn) Close() error {
	var err error
	c.once.Do(func() {
		// 物理路径关闭不是逻辑FIN；先关底层socket，避免close_notify等待不读的入口。
		if conn, ok := c.Conn.(*tls.Conn); ok {
			_ = conn.NetConn().Close()
		}
		err = c.Conn.Close()
		c.owner.mu.Lock()
		delete(c.owner.active, c)
		c.owner.mu.Unlock()
	})
	return err
}
