package kernel

import (
	"context"
	"net"
	"net/netip"

	"github.com/aegispanel/nodeagent/flesswire"
)

// 调用方持有适配器锁；失败由startListeners统一关闭本次已经创建的资源。
func (a *flessAdapter) setupFlessRelay(ctx context.Context, scope [16]byte, cfg *flessRelayConfig) error {
	security, err := cfg.security()
	if err != nil {
		return err
	}
	if cfg.Role == "entry" {
		a.entryRelay, err = flesswire.NewEntryRelay(ctx, flesswire.EntryRelayOptions{
			Scope: scope, Security: security,
			Dial: func(ctx context.Context) (net.Conn, error) {
				return a.relayDialer.DialContext(ctx, "tcp", cfg.Address)
			},
		})
		return err
	}
	a.ownerRelay, err = flesswire.NewOwnerRelay(ctx, a.asymmetric, security)
	if err != nil {
		return err
	}
	a.relayListener, err = net.Listen("tcp", cfg.Address)
	if err != nil {
		endpoint, _ := netip.ParseAddrPort(cfg.Address)
		return asExternalPortInUse([]portKey{{port: int(endpoint.Port()), l4: "tcp"}}, err)
	}
	return nil
}

func (a *flessAdapter) acceptFlessOwnerRelay() {
	defer a.wg.Done()
	runAcceptLoop(a.ctx.Done(), a.relayListener.Accept, func(conn net.Conn) {
		a.mu.Lock()
		// 名额由 OwnerRelay 自己管（512），不占用户入口的认证前名额。
		if a.closed {
			a.mu.Unlock()
			_ = conn.Close()
			return
		}
		a.active[conn] = struct{}{}
		a.wg.Add(1)
		a.mu.Unlock()
		goGuardedConn(conn, func() {
			defer a.wg.Done()
			defer func() { a.mu.Lock(); delete(a.active, conn); a.mu.Unlock() }()
			if err := a.ownerRelay.ServeConn(a.ctx, conn); err != nil {
				a.connErr.conn(StageSession, conn, err)
			}
		})
	})
}
