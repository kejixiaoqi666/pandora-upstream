package reality

import (
	"net"
	"time"
)

// Host 是 REALITY 监听器向宿主（内核）要的几样东西：来源防御的握手名额与拖延、
// 认证前被拒时的回落转发、ClientHello 观测、接客循环。传输包因此不依赖内核的
// 防御与回落实现。除 HandshakeTimeout 外的方法都在握手路径上被调用，实现必须并发安全。
type Host interface {
	// RunAcceptLoop 是带退避的 Accept 循环：accept 出错按退避重试，done 关闭或底层监听器已关时返回。
	RunAcceptLoop(done <-chan struct{}, accept func() (net.Conn, error), handle func(net.Conn))
	// AcquireHandshake 按来源取握手名额。ok 为 false 时调用方直接关连接；
	// 否则 release 必须被调用（可重复调用）。
	AcquireHandshake(remote net.Addr) (release func(), ok bool)
	// Tarpit 返回握手前要固定延迟的时长；d > 0 时延迟结束后必须调用 release。
	Tarpit(remote net.Addr) (d time.Duration, release func())
	// Fallback 把认证前被拒的连接 raw 整个转给 target（上游 dest 的连接）：
	// 实现自己负责来源与全局的回落名额，没名额时什么都不做。target 由调用方关闭。
	Fallback(remote net.Addr, raw, target net.Conn)
	// ObserveClientHello 在服务端解出 ClientHello 之后被调用，不得阻塞或 panic。
	ObserveClientHello(remote net.Addr, hello []byte)
	// ObserveShortID 在认证通过、且客户端用的是专属 short_id（后 4 字节带码）时被调用，sni 是这次握手的 SNI；不得阻塞或 panic。
	ObserveShortID(local, remote net.Addr, sni string, shortID [8]byte)
	// HandshakeTimeout 是拨 dest 的超时。
	HandshakeTimeout() time.Duration
}
