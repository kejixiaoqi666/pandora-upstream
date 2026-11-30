package kernel

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/flesswire"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/route"
	"github.com/sagernet/sing/common/auth"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/uot"
)

var errFlessRefused = errors.New("connection failed")

func (a *flessAdapter) NewConnectionEx(ctx context.Context, raw net.Conn, source, dest M.Socksaddr, onClose N.CloseHandlerFunc) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = raw.Close()
		return
	}
	a.wg.Add(1)
	a.mu.Unlock()
	goGuarded(raw, func() {
		defer a.wg.Done()
		defer raw.Close()
		if onClose != nil {
			defer onClose(nil)
		}
		confirmed := false
		defer func() {
			if !confirmed {
				// Fless 的目标状态封装是权威确认，AnyTLS v2 SYNACK 仍维持原始语义。
				_ = N.ReportHandshakeFailure(raw, errFlessRefused)
				_, _ = flesswire.AcceptStream(raw, false)
			}
		}()
		password, ok := auth.UserFromContext[string](ctx)
		if !ok {
			return
		}
		epoch := a.sessions.epoch()
		user, ok := a.lookupFlessUser(password)
		bound, asymmetric := ctx.Value(flessIdentityKey{}).(int64)
		if !ok || (asymmetric && bound != user.ID) {
			a.connErr.addr(StageSession, source.TCPAddr(), base.MarkConnError(base.ConnErrAuth, errFlessRefused))
			return
		}
		outer, _ := ctx.Value(flessOuterKey{}).(net.Conn)
		if outer == nil {
			return
		}
		_ = outer.SetReadDeadline(time.Time{})
		slot, _ := ctx.Value(flessPreauthKey{}).(*slotEntry)
		a.preauth.unregister(slot)
		sess := a.sessions.open(user, epoch, raw, outer)
		if sess == nil {
			return
		}
		defer sess.close()
		if !a.online.enter(user, source.AddrString()) {
			a.connErr.addr(StageSession, source.TCPAddr(), base.DeviceLimitError("fless"))
			return
		}
		defer a.online.leave(user, source.AddrString())
		requestCtx, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		udp := dest.Fqdn == uot.MagicAddress
		var upstream net.Conn
		if !udp {
			meta := route.Meta{Domain: dest.Fqdn, IP: dest.Addr, Port: dest.Port, Network: "tcp", Protocol: "fless", SourceIP: source.Addr, SourcePort: source.Port, UserID: user.ID}
			var err error
			upstream, err = a.plane.DialTCP(requestCtx, meta, dest)
			if err != nil {
				a.connErr.addr(StageSession, source.TCPAddr(), err)
				return
			}
			defer upstream.Close()
		}
		if err := N.ReportConnHandshakeSuccess(raw, upstream); err != nil {
			return
		}
		stream, err := flesswire.AcceptStream(raw, true)
		if err != nil {
			return
		}
		confirmed = true
		if udp {
			if err := a.handleFlessUOT(ctx, stream, source, user, sess); err != nil {
				a.connErr.addr(StageSession, source.TCPAddr(), err)
			}
			return
		}
		sess.relay(stream, upstream, core.RelayOptions{Limiter: a.limiters.For(user)})
	})
}

func (a *flessAdapter) handleFlessUOT(ctx context.Context, stream net.Conn, source M.Socksaddr, user core.User, sess *userSession) error {
	return relayStreamUOT(ctx, stream, a.plane, sourceMeta("fless", user, source, "udp"), user, sess, &a.udpQuota, &a.limiters, func(err error) {
		a.connErr.addr(StageSession, source.TCPAddr(), err)
	})
}
