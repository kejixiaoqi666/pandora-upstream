package kernel

import (
	"context"
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/frawwire"
	"github.com/aegispanel/nodeagent/internal/streamframe"
	M "github.com/sagernet/sing/common/metadata"
)

// frawServerPeerIdle：服务端 Peer 没有任何通道满 5 分钟就关闭（用户 11-16 定「空闲回收」）。新客户端 1 分钟
// 自行回收，这里兜住不回收的旧客户端；一个空闲媒体 Peer 每分钟约耗 1.2 秒 CPU，并占着在线设备名额。
const frawServerPeerIdle = 5 * time.Minute

func (a *frawAdapter) acceptOffer(request context.Context, id, offer string) (string, error) {
	epoch := a.sessions.epoch()
	a.mu.Lock()
	user, exists := a.users[id]
	if a.closed || !exists || len(a.peers)+a.preparing >= 128 || !frawwire.SignalCredentialMatches(request, user.UUID) {
		a.mu.Unlock()
		return "", errors.New("fraw session refused")
	}
	// 先预留 worker，保证入站 Close 不会在建立 Peer 的中途返回。
	media := a.media()
	a.preparing++
	a.wg.Add(1)
	a.mu.Unlock()
	defer a.wg.Done()
	defer func() { a.mu.Lock(); a.preparing--; a.mu.Unlock() }()
	address, _ := request.Value(frawSourceKey{}).(string)
	source := M.ParseSocksaddr(address).Unwrap()
	if !source.IsIP() {
		return "", errors.New("fraw source unavailable")
	}
	if !a.online.enter(user, source.AddrString()) {
		return "", errors.New("fraw device limit")
	}
	owned := false
	defer func() {
		if !owned {
			a.online.leave(user, source.AddrString())
		}
	}()
	peer, err := frawwire.NewPeer(a.ctx, frawwire.PeerOptions{
		Network: a.network, AllowIP: a.allowIP, AllowRemoteIP: a.allowPeer, Media: media, IdleTimeout: frawServerPeerIdle,
		Handle: func(ctx context.Context, conn net.Conn) { a.handleFrawStream(ctx, conn, user, source) },
	})
	if err != nil {
		return "", err
	}
	sess := a.sessions.open(user, epoch, peer)
	if sess == nil {
		_ = peer.Close()
		return "", errSessionRevoked
	}
	failed := true
	defer func() {
		if failed {
			_ = peer.Close()
			sess.close()
		}
	}()
	a.mu.Lock()
	current, active := a.users[id]
	if a.closed || !active || current.UUID != user.UUID {
		a.mu.Unlock()
		return "", errors.New("fraw session refused")
	}
	a.peers[peer] = struct{}{}
	a.mu.Unlock()
	answer, err := peer.Answer(request, offer)
	if err != nil {
		a.mu.Lock()
		delete(a.peers, peer)
		a.mu.Unlock()
		return "", err
	}
	// 名额由 Peer owner 拥有，HTTP 响应结束不能取消已认证 WebRTC 会话。
	a.mu.Lock()
	if a.closed {
		delete(a.peers, peer)
		a.mu.Unlock()
		return "", net.ErrClosed
	}
	a.wg.Add(1)
	a.mu.Unlock()
	owned, failed = true, false
	go func() {
		defer a.wg.Done()
		defer a.online.leave(user, source.AddrString())
		defer sess.close()
		<-peer.Done()
		_ = peer.Close()
		a.mu.Lock()
		delete(a.peers, peer)
		a.mu.Unlock()
	}()
	return answer, nil
}

func (a *frawAdapter) handleFrawStream(ctx context.Context, raw net.Conn, user core.User, source M.Socksaddr) {
	command, dest, err := frawwire.ReadRequest(raw)
	if err != nil {
		a.connErr.addr(StageSession, source.TCPAddr(), err)
		return
	}
	// 用户属性使用当前快照；凭据重置或撤销即拒绝，不能靠已建的通道继续服务。
	a.mu.RLock()
	current, active := a.users[strconv.FormatInt(user.ID, 10)]
	active = active && current.UUID == user.UUID && !a.closed
	a.mu.RUnlock()
	if !active {
		_, _ = streamframe.Accept(raw, false)
		return
	}
	user = current
	counter := a.sessions.retain(user)
	if counter == nil {
		_, _ = streamframe.Accept(raw, false)
		return
	}
	defer a.sessions.release(counter)
	sess := &userSession{counter: counter}
	meta := sourceMeta("fraw", user, source, "tcp")
	meta.Domain, meta.IP, meta.Port = dest.Fqdn, dest.Addr, dest.Port
	var upstream net.Conn
	if command == frawwire.CommandTCP {
		dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		upstream, err = a.plane.DialTCP(dialCtx, meta, dest)
		cancel()
		if err != nil {
			a.connErr.addr(StageSession, source.TCPAddr(), err)
			_, _ = streamframe.Accept(raw, false)
			return
		}
		defer upstream.Close()
	}
	stream, err := streamframe.Accept(raw, true)
	if err != nil {
		return
	}
	if command == frawwire.CommandUDP {
		meta.Network = "udp"
		// 下行数据报一条条写，承载按消息收发，写忙时攒成一条发，消息条数不再卡住 UDP 吞吐。
		err := relayStreamUOT(ctx, streamframe.Coalesce(stream), a.plane, meta, user, sess, &a.udpQuota, &a.limiters, func(err error) { a.connErr.addr(StageSession, source.TCPAddr(), err) })
		if err != nil {
			a.connErr.addr(StageSession, source.TCPAddr(), err)
		}
		return
	}
	sess.relay(stream, upstream, core.RelayOptions{Limiter: a.limiters.For(user)})
}
