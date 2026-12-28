package kernel

import (
	"context"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/internal/nativewire/quiclife"
)

// 热升级后的上一代排空时，关掉此刻里面没有流的外层会话（xiaobai 12-20 定）。
//
// AnyTLS 客户端把用完的会话放回空闲池、下一个请求先复用最新的那条；Hysteria2、TUIC
// 在一条 QUIC 连接上开全部的流。这些外层会话属于上一代进程，上一代不关它们，客户端的
// 新流就一直进上一代，整台机器很难同时空下来，上一代只能等到 72 小时的硬上限连在传的
// 一起断。现在上一代每一拍把「没有在途 TCP 流、UDP 会话都没收发、这样已经持续
// drainLimits.outerIdle」的外层会话关掉，客户端在自己空下来时重连到新一代；正在传的不动。
//
// 关的那一刻客户端可能正好在这条会话上开新流，那个请求会失败（参考客户端开流失败不重试）：
// 协议里没有「别再用这条会话」的信号，这个窗口躲不掉，只能靠空够一段时间才关压低。
// 各协议实测的失败率与取值见 .agents/rules/pdnd-node-panel-upgrade.md「热升级与上一代」。
//
// 表只记过至少一条已认证流的外层会话：认证前、回落到诱饵站的连接不登记，不会被关。

// outerRef 是一条流所在的外层会话：key 认会话，done 在会话结束时取消（据此注销），
// close 关掉它。
type outerRef struct {
	key   any
	done  context.Context
	close func()
}

type outerRefKey struct{}

func withOuterRef(ctx context.Context, ref *outerRef) context.Context {
	return context.WithValue(ctx, outerRefKey{}, ref)
}

// outerRefFrom 取一条流的外层会话：AnyTLS 由适配器挂上，Hysteria2 / TUIC 由 fork 挂上
// QUIC 连接（quiclife.WithConn）。都没有时返回 nil，这条流不进外层会话表。
func outerRefFrom(ctx context.Context) *outerRef {
	if ref, ok := ctx.Value(outerRefKey{}).(*outerRef); ok {
		return ref
	}
	if c := quiclife.ConnFrom(ctx); c != nil {
		return &outerRef{key: c, done: c.Context(), close: func() { _ = c.CloseWithError(0, "") }}
	}
	return nil
}

// packetActivity 由 nativewire 的 hy2 / TUIC UDP 会话实现：最后一次收发包的时刻。
type packetActivity interface {
	LastActive() (time.Time, bool)
}

type outerSessions struct {
	mu sync.Mutex
	m  map[any]*outerSession
}

type outerSession struct {
	close   func()
	streams int
	// udp 是这条会话上的 UDP 会话；报不出最后活动时刻的按在用算（记进 streams）。
	udp     map[packetActivity]struct{}
	since   time.Time // 最后一条流或 UDP 会话结束的时刻
	closing bool
}

// enter 登记一条流（或报不出活动时刻的 UDP 会话）进入外层会话。外层会话已被关时返回 false，
// 调用方拒掉这条流。ref 为 nil 时不登记、返回 true。
func (o *outerSessions) enter(ref *outerRef) bool {
	return o.join(ref, nil)
}

// enterPacket 登记一个 UDP 会话；它报得出最后活动时刻时按活动判空闲，否则与流相同。
func (o *outerSessions) enterPacket(ref *outerRef, conn any) bool {
	p, _ := conn.(packetActivity)
	return o.join(ref, p)
}

func (o *outerSessions) join(ref *outerRef, p packetActivity) bool {
	if ref == nil {
		return true
	}
	o.mu.Lock()
	s := o.m[ref.key]
	created := s == nil
	if created {
		if o.m == nil {
			o.m = make(map[any]*outerSession)
		}
		s = &outerSession{close: ref.close}
		o.m[ref.key] = s
	}
	if s.closing {
		o.mu.Unlock()
		return false
	}
	if p != nil {
		if s.udp == nil {
			s.udp = make(map[packetActivity]struct{})
		}
		s.udp[p] = struct{}{}
	} else {
		s.streams++
	}
	o.mu.Unlock()
	if created {
		// 外层会话结束即注销；已经结束时立即执行，晚到的流也不会留下表项。
		context.AfterFunc(ref.done, func() { o.forget(ref.key, s) })
	}
	return true
}

// leave 与 enter / enterPacket 成对调用（conn 与 enterPacket 传的同一个，流传 nil）。
func (o *outerSessions) leave(ref *outerRef, conn any) {
	if ref == nil {
		return
	}
	p, _ := conn.(packetActivity)
	o.mu.Lock()
	defer o.mu.Unlock()
	s := o.m[ref.key]
	if s == nil {
		return
	}
	if p != nil {
		delete(s.udp, p)
	} else {
		s.streams--
	}
	s.since = time.Now()
}

func (o *outerSessions) forget(key any, s *outerSession) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m[key] == s {
		delete(o.m, key)
	}
}

// closeIdle 关掉空闲满 after 的外层会话，返回这次关了几条。
func (o *outerSessions) closeIdle(now time.Time, after time.Duration) int {
	var closers []func()
	o.mu.Lock()
	for _, s := range o.m {
		if s.closing || s.streams > 0 || now.Sub(s.since) < after || packetsBusy(s.udp, now, after) {
			continue
		}
		s.closing = true
		closers = append(closers, s.close)
	}
	o.mu.Unlock()
	for _, f := range closers {
		// TLS 的 close_notify 可能等写截止，不在排空的节拍里等。
		go f()
	}
	return len(closers)
}

func packetsBusy(udp map[packetActivity]struct{}, now time.Time, after time.Duration) bool {
	for p := range udp {
		last, ok := p.LastActive()
		if !ok || now.Sub(last) < after {
			return true
		}
	}
	return false
}

// outerTracker 由按外层会话承载多条流的适配器实现。
type outerTracker interface {
	outerSessionTable() *outerSessions
}

// CloseIdleOuter 只在热升级后的上一代里调用（pandora-native 的 drainOld 每拍一次）：关掉
// 空闲满 after 的外层会话，返回这次关了几条。
func (c *NativeCore) CloseIdleOuter(after time.Duration) int {
	return c.closeIdleOuterAt(time.Now(), after)
}

// closeIdleOuterAt 是 CloseIdleOuter 的本体，按给定的此刻判空闲；测试据此不必真等时限。
func (c *NativeCore) closeIdleOuterAt(now time.Time, after time.Duration) int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n := 0
	for _, in := range c.inbounds {
		in.mu.RLock()
		a := in.adapter
		if w, ok := a.(interface{ innerAdapter() Adapter }); ok {
			// ShadowTLS：复用会话跑在内层 Shadowsocks 上。
			a = w.innerAdapter()
		}
		if t, ok := a.(outerTracker); ok {
			n += t.outerSessionTable().closeIdle(now, after)
		}
		in.mu.RUnlock()
	}
	return n
}
