package kernel

import (
	"context"
	"net"
	"net/netip"

	"github.com/aegispanel/nodeagent/flesswire"
	"github.com/aegispanel/nodeagent/internal/handoff"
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
				return a.relayDial(ctx, "tcp", cfg.Address)
			},
		})
		return err
	}
	a.ownerRelay, err = flesswire.NewOwnerRelay(ctx, a.asymmetric, security)
	if err != nil {
		return err
	}
	a.relayListener, err = handoff.Listen("tcp", cfg.Address)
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
		if a.closed {
			a.mu.Unlock()
			_ = conn.Close()
			return
		}
		a.active[conn] = struct{}{}
		a.wg.Add(1)
		a.mu.Unlock()
		// owner 端口要公网可达，准入之前分两段按来源占名额（同源上限、满了踢最老的）：mTLS 握完之前按对端地址，
		// 握完、读到转交头之后按原始来源；回出 {1,0} 才计入 OwnerRelay 的 512。不带凭据的连接、经入口转来
		// 不发票据的空连接都挤不掉已准入的路径。与用户入口的认证前名额分开。
		slot, _ := a.ownerPreauth.register(conn)
		goGuardedConn(conn, func() {
			defer a.wg.Done()
			defer a.ownerPreauth.unregister(slot)
			defer func() { a.mu.Lock(); delete(a.active, conn); a.mu.Unlock() }()
			hooks := flesswire.OwnerRelayHooks{
				Handshaked: func() { a.ownerPreauth.unregister(slot) },
				Pending: func(path net.Conn) func() {
					pending, _ := a.ownerPending.register(path)
					return func() { a.ownerPending.unregister(pending) }
				},
			}
			if err := a.ownerRelay.ServeConn(a.ctx, conn, hooks); err != nil {
				a.connErr.conn(StageSession, conn, err)
			}
		})
	})
}
