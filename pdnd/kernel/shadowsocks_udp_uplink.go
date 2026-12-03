package kernel

import (
	"context"
	"errors"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/aegispanel/nodeagent/outbound"
	"net"
	"net/netip"
	"time"
)

// ssUDPResolve 与 ssUDPResolveTTL 是域名目标的解析函数与会话内缓存时长（与 hy2 同值）；做成变量只为测试替换。
var (
	ssUDPResolve    = resolveUDPAddr
	ssUDPResolveTTL = hy2UDPResolveTTL
)

// ssUDPUplinkMaxDebt 是 UDP 上行包最多能预支多长时间的令牌，与 hy2 / TUIC 的 UDP 同值
// （理由见 datagram_relay.go 的 udpUplinkMaxDebt）。
const ssUDPUplinkMaxDebt = udpUplinkMaxDebt

// allowUplink 按会话的限速器给 n 字节上行放行或丢弃，不阻塞。
func (s *ssUDPSession) allowUplink(n int) bool {
	if s.limiter == nil {
		return true
	}
	now := time.Now()
	r := s.limiter.ReserveN(now, n)
	if !r.OK() {
		return false
	}
	if r.DelayFrom(now) > ssUDPUplinkMaxDebt {
		r.CancelAt(now)
		return false
	}
	return true
}

// holdDevice 确认会话占着在线设备；之前因上行空闲让出过就重新 enter。返回 false 表示占不到
// （别的设备占满名额）或会话已收尾。
func (s *ssUDPSession) holdDevice() bool {
	if s.deviceHeld.Load() {
		return true
	}
	s.devMu.Lock()
	defer s.devMu.Unlock()
	if s.devDone {
		return false
	}
	if s.device {
		return true
	}
	if !s.hub.udpOnline.enter(s.coreUser, s.ip) {
		return false
	}
	s.device = true
	s.deviceHeld.Store(true)
	return true
}

// releaseIdleDevice 在最近一次上行早于 cutoff（UnixNano）时让出在线设备，会话保留。
// 与 holdDevice 的无锁快查有一个很小的窗口：快查刚看到 deviceHeld 为真、这里随即让出，
// 那一个包不占设备放行，下一个包重新 enter。
func (s *ssUDPSession) releaseIdleDevice(cutoff int64) {
	s.devMu.Lock()
	defer s.devMu.Unlock()
	if s.device && s.lastUplink.Load() < cutoff {
		s.hub.udpOnline.leave(s.coreUser, s.ip)
		s.device = false
		s.deviceHeld.Store(false)
	}
}

// releaseDevice 是收尾时的撤销：还占着就 leave，之后 holdDevice 一律返回 false。
func (s *ssUDPSession) releaseDevice() {
	s.devMu.Lock()
	defer s.devMu.Unlock()
	if s.device {
		s.hub.udpOnline.leave(s.coreUser, s.ip)
	}
	s.device = false
	s.devDone = true
	s.deviceHeld.Store(false)
}

// roam 把会话的回包地址换成 to（SIP022：服务端按 session id 路由，客户端换网络后来源地址会变，
// 回包发往最近一次验证通过的来源）。设备键随之换：占着设备时先 leave 旧 IP 再 enter 新 IP，
// 占不到就取消会话并返回 false；会话已收尾也返回 false。
func (s *ssUDPSession) roam(to netip.AddrPort) bool {
	s.devMu.Lock()
	defer s.devMu.Unlock()
	if s.devDone {
		return false
	}
	ip := to.Addr().String()
	if ip != s.ip && s.device {
		s.hub.udpOnline.leave(s.coreUser, s.ip)
		if !s.hub.udpOnline.enter(s.coreUser, ip) {
			s.device = false
			s.deviceHeld.Store(false)
			s.cancel()
			return false
		}
	}
	s.ip = ip
	addr := to
	s.client.Store(&addr)
	return true
}

// forwardUDP 把明文 payload 发往 s 的上游。每个认证通过、归到本会话的上行包都算客户端
// 活跃（含被限速丢掉的）；设备名额让出过就在这里重新占，占不到就关会话。
func (h *ssUDPHub) forwardUDP(s *ssUDPSession, dest vlessDestination, payload []byte) error {
	s.lastUplink.Store(time.Now().UnixNano())
	if !s.holdDevice() {
		if s.ctx.Err() != nil {
			return nil // 会话已在收尾（devDone），不是设备超限
		}
		s.cancel()
		return base.DeviceLimitError(h.udpProto)
	}
	if !s.ready.Load() && s.enqueuePending(dest, payload) {
		return nil
	}
	n, err := s.writeUplink(dest, payload)
	if n > 0 {
		s.sess.addUp(int64(n))
	}
	if err != nil && (errors.Is(err, net.ErrClosed) || s.ctx.Err() != nil) {
		return nil
	}
	return err
}

// enqueuePending 在会话还没建好上游时把包放进小队列并返回 true（队列满就丢、计
// udpDrops.pending，同样返回 true）；上游已建好返回 false，由调用方直接写。
func (s *ssUDPSession) enqueuePending(dest vlessDestination, payload []byte) bool {
	s.estMu.Lock()
	defer s.estMu.Unlock()
	if s.upstream != nil {
		return false
	}
	if len(s.pending) >= ssUDPPendingMax {
		s.hub.udpDrops.pending.Add(1)
		return true
	}
	s.pending = append(s.pending, ssUDPPendingPacket{
		dest:    dest,
		payload: append([]byte(nil), payload...),
	})
	return true
}

// writeUplink 把已解密的负载发往上游。上行在读循环、慢路径 worker 或会话 goroutine 里调用，
// 都不能阻塞：限速见 allowUplink。限速在复查路由之前：超速的包不复查、不为它发起解析（Peek 的
// 在途名额全进程共用），超速用户刷不同域名也占不到名额；判路由时发往新目标的包还可能做一次单包 QUIC 嗅探
// （udpRouteMatches，约 6µs），超速的包也不在共用的读循环里白付这份开销。代价是被路由丢掉的包也扣这个用户的令牌。
func (s *ssUDPSession) writeUplink(dest vlessDestination, payload []byte) (int, error) {
	if !s.allowUplink(len(payload)) {
		s.hub.udpDrops.rate.Add(1)
		return 0, nil
	}
	routed, allow, pending := s.routeAllows(dest, payload)
	if !allow {
		if pending {
			s.hub.udpDrops.resolve.Add(1) // 路由要等解析：与下面域名目标解析期间丢的包同一类
		} else {
			s.hub.udpDrops.route.Add(1)
		}
		return 0, nil
	}
	if dest.IP.IsValid() {
		ip := dest.IP.Unmap()
		addr := &net.UDPAddr{IP: ip.AsSlice(), Port: int(dest.Port)}
		n, err := s.upstream.WriteTo(payload, addr)
		return n, err
	}
	target := ssUDPTarget(dest)
	s.mu.Lock()
	// 缓存只在同一个目标、同一次分流（同一个 Routed）时命中，理由同 hy2UDPResolver.resolve。
	if s.lastAddr != nil && s.lastDest == target && s.lastVia == routed && time.Since(s.resolved) < ssUDPResolveTTL {
		addr := s.lastAddr
		s.mu.Unlock()
		n, err := s.upstream.WriteTo(payload, addr)
		return n, err
	}
	// 域名没命中缓存：解析另起 goroutine 做，不能在所有用户共用的读循环里阻塞；同一
	// 会话同时只解一个，解析期间到的包丢掉（UDP 允许丢包，客户端会重发）。
	if s.resolving {
		s.mu.Unlock()
		s.hub.udpDrops.resolve.Add(1)
		return 0, nil
	}
	s.resolving = true
	copyPayload := append([]byte(nil), payload...)
	s.mu.Unlock()
	s.hub.udpWG.Add(1)
	go func() {
		defer s.hub.udpWG.Done()
		ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
		defer cancel()
		addr, err := ssUDPResolve(outbound.WithRouted(ctx, routed), s.upstream, target)
		s.mu.Lock()
		s.resolving = false
		if err == nil {
			s.lastDest, s.lastVia, s.lastAddr, s.resolved = target, routed, addr, time.Now()
		}
		s.mu.Unlock()
		if err != nil {
			return
		}
		if n, _ := s.upstream.WriteTo(copyPayload, addr); n > 0 {
			s.sess.addUp(int64(n))
		}
	}()
	return 0, nil
}
