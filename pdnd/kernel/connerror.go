package kernel

import (
	"github.com/aegispanel/nodeagent/kernel/base"
	"net"
)

// ============================================================
//  上报出口
// ============================================================

// connErrorReporter 把 hook、入站 tag、协议名在 Start 时绑一次。
//
// 十几个协议、几十个失败点，每处都手写 reportAdapterConnError(a.hook,
// a.spec.Config.Tag, "xxx", ...) 的话，协议名迟早会有一处抄错。零值可用：
// hook 为 nil 时所有调用都是空操作，测试里直接构造的适配器不用关心它。
type connErrorReporter struct {
	hook     func(ConnError)
	tag      string
	protocol string
}

func newConnErrorReporter(hooks AdapterHooks, spec InboundSpec, protocol string) connErrorReporter {
	return connErrorReporter{hook: hooks.OnConnError, tag: spec.Config.Tag, protocol: protocol}
}

// conn 上报一条手上有 net.Conn 的失败，对端地址从连接上取。
func (r connErrorReporter) conn(stage string, conn net.Conn, err error) {
	reportAdapterConnError(r.hook, r.tag, r.protocol, stage, conn, err)
}

// addr 上报一条只有对端地址（或连地址都没有）的失败。
func (r connErrorReporter) addr(stage string, remote net.Addr, err error) {
	reportAdapterConnErrorAddr(r.hook, r.tag, r.protocol, stage, remote, err)
}

// request 上报一条 HTTP 承载上的失败，对端地址只有 http.Request.RemoteAddr 那个字符串。
func (r connErrorReporter) request(stage string, remoteAddr string, err error) {
	var remote net.Addr
	if remoteAddr != "" {
		remote = base.StringAddr(remoteAddr)
	}
	r.addr(stage, remote, err)
}

// realityHandshake 的签名正好是 RealityListener.SetHandshakeErrorHandler 要的：
// REALITY 握手在 listener 内部完成，失败的连接根本到不了适配器的 acceptLoop，
// 不在 listener 上接这一道，握手层的失败永远看不到。
func (r connErrorReporter) realityHandshake(remote net.Addr, err error) {
	r.addr(StageTLSHandshake, remote, err)
}
