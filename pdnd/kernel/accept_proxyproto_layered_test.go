package kernel

import (
	"net"
	"net/netip"
	"testing"
)

type ppAddrConn struct {
	net.Conn
	remote net.Addr
}

func (c ppAddrConn) RemoteAddr() net.Addr { return c.remote }

// ppLayeredConn 模拟 REALITY 握手后的连接：NetConn() 指向内层连接。
type ppLayeredConn struct {
	net.Conn
	inner net.Conn
}

func (c ppLayeredConn) NetConn() net.Conn    { return c.inner }
func (c ppLayeredConn) RemoteAddr() net.Addr { return c.inner.RemoteAddr() }

func TestProxyProtocolNotReappliedOnLayeredListener(t *testing.T) {
	entry := &net.TCPAddr{IP: net.ParseIP("203.0.113.5"), Port: 443}
	cfg := DefaultDefenseConfig()
	cfg.ProxyProtocolFrom = []netip.Prefix{netip.MustParsePrefix("203.0.113.5/32")}

	raw := ppAddrConn{remote: entry}
	if !proxyProtocolTrusted(raw, &cfg) {
		t.Fatal("裸连接来自可信前置，应读 PROXY 头")
	}
	// 内层读头时没带头：proxyConn 的来源仍是前置地址
	pc := &proxyConn{Conn: raw, remote: entry}
	outer := ppLayeredConn{inner: pc}
	if proxyProtocolTrusted(outer, &cfg) {
		t.Fatal("内层已处理过 PROXY 头的连接，外层不能再处理（否则 REALITY 会话取不到）")
	}
	if proxyProtocolTrusted(pc, &cfg) {
		t.Fatal("proxyConn 本身不能再处理")
	}
}
