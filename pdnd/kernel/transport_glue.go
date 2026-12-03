package kernel

import (
	"net"
	"time"

	"github.com/aegispanel/nodeagent/kernel/transport/reality"
)

// 本文件是传输包与内核之间的胶水（分层守卫里的装配文件）：把 REALITY 传输要的宿主能力
// （来源防御、回落转发、ClientHello 观测、接客循环）接到内核实现上，并用别名保持内核里
// 原有的名字，协议文件不用改。

type (
	RealityServerConfig = reality.ServerConfig
	RealitySession      = reality.Session
	RealityListener     = reality.Listener
	RealityDialContext  = reality.DialContext
)

var (
	ParseRealityServerConfig  = reality.ParseServerConfig
	InspectRealityConn        = reality.Inspect
	RealitySessionFromContext = reality.SessionFromContext
)

// ListenReality 在 address 上起 REALITY 监听器，宿主能力由内核提供。dial 为 nil 时用传输包的缺省
// （只连公网、不连本机；kernel 包的测试经 testRealityDestDial 放开回环）。
func ListenReality(network, address string, spec RealityServerConfig, dial RealityDialContext) (*RealityListener, error) {
	if dial == nil {
		dial = testRealityDestDial
	}
	return reality.Listen(network, address, spec, dial, realityHost{})
}

// testRealityDestDial 只给 kernel 包自己的测试放开回环上的 dest（TestMain 设），生产里一直是 nil。
var testRealityDestDial RealityDialContext

// realityDestDial 是入站拨 REALITY dest 用的拨号函数：宿主经钩子给了就用它，否则是 nil，
// 由传输包用缺省（只连公网、不连本机）。
func realityDestDial(hooks AdapterHooks) RealityDialContext {
	if hooks.RealityDestDial != nil {
		return hooks.RealityDestDial
	}
	return testRealityDestDial
}

// realityHost 实现 reality.Host。
type realityHost struct{}

func (realityHost) RunAcceptLoop(done <-chan struct{}, accept func() (net.Conn, error), handle func(net.Conn)) {
	runAcceptLoop(done, accept, handle)
}

func (realityHost) AcquireHandshake(remote net.Addr) (func(), bool) {
	slot := new(guardSlot)
	if !defaultSourceGuard.acquireHandshake(remote, slot) {
		return nil, false
	}
	return slot.release, true
}

func (realityHost) Tarpit(remote net.Addr) (time.Duration, func()) {
	slot := new(guardSlot)
	d := defaultSourceGuard.tarpit(remote, slot)
	if d <= 0 {
		return 0, nil
	}
	return d, slot.release
}

func (realityHost) Fallback(remote net.Addr, raw, target net.Conn) {
	var slot guardSlot
	if !defaultSourceGuard.acquireFallback(remote, &slot) {
		return
	}
	if acquireProbeFallbackSlot() {
		relayProbeFallback(raw, nil, target)
		releaseProbeFallbackSlot()
	}
	slot.release()
}

func (realityHost) ObserveClientHello(remote net.Addr, hello []byte) {
	observeRealityHello(remote, hello)
}

func (realityHost) ObserveShortID(local, remote net.Addr, sni string, shortID [8]byte) {
	observeRealityShortID(local, remote, sni, shortID)
}

func (realityHost) HandshakeTimeout() time.Duration { return inboundHandshakeTimeout }
