package kernel

import (
	"bufio"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/pires/go-proxyproto"
)

// 可信前置的 PROXY protocol（自家中转入口 → 节点）。
//
// 中转入口把所有客户端的连接折成入口自己的地址，节点的防御、设备数、路由来源看到的都是入口；入口
// 又因为有真用户认证过而永久免限，等于防御对中转后的节点失明。入口端（ANY 的 `send_proxy_protocol`）
// 在每条转发的 TCP 连接前面带一个 PROXY 头（v1 文本或 v2 二进制），节点在这里读出真实客户端地址，
// 之后整条连接的 RemoteAddr 就是真实地址，下游所有按来源判定的逻辑一行不改。
//
// 安全边界：
//   - 只对 defense.json 的 proxy_protocol.from 网段读头，其他来源的字节一律当协议数据，谁也伪造不了来源；
//   - 可信来源没带头（入口还没逐条规则开 PROXY 的过渡期）按入口自己的地址照常服务；头非法关连接；
//   - 读头在连接自己的 goroutine 里、限时 proxyHeaderTimeout，accept 循环不阻塞；同时等头的连接数
//     有上限 proxyPendingMax，超出的直接关（可信入口被打穿时不至于把节点的 goroutine 撑爆）；
//   - 面板的 L4/L5 丢弃规则在读出真实地址之后再判一次（accept 循环那一次判的是入口地址，入口永不丢）。
//
// 只有 TCP：hy2 / TUIC / Juicity 的 UDP 入口不带 PROXY 头，这些来源仍是入口地址（也在 infrastructure 里）。

const (
	// proxyHeaderTimeout 是等 PROXY 头的时限：入口一建连就发头，5 秒还不到就是坏掉了。
	proxyHeaderTimeout = 5 * time.Second
	// proxyPendingMax 是同时在等头的连接数上限。
	proxyPendingMax = 1024
)

var (
	proxyPending      atomic.Int32
	proxyHeaderErrors atomic.Int64
	proxyMissingLog   atomic.Int64
)

// proxyProtocolTrusted 判断一条刚 accept 的连接是否来自可信前置。
func proxyProtocolTrusted(conn net.Conn, cfg *DefenseConfig) bool {
	// 分层监听（REALITY：内层收裸 TCP、握手后外层再过一遍 accept 循环）里，内层已经处理过 PROXY 头的连接
	// 不能再处理一次：没带头时来源仍是前置地址，外层会再包一层 proxyConn，REALITY 会话就取不到了。
	if alreadyProxyProcessed(conn) {
		return false
	}
	from := proxyProtocolPrefixes(cfg)
	if len(from) == 0 {
		return false
	}
	ta, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok || ta == nil {
		return false
	}
	a, ok := netip.AddrFromSlice(ta.IP)
	if !ok {
		return false
	}
	_, ok = prefixOf(a.Unmap().WithZone(""), from)
	return ok
}

// acceptProxyProtocol 在连接自己的 goroutine 里读 PROXY 头，成功后把换了来源地址的连接交给 handle。
func acceptProxyProtocol(conn net.Conn, handle func(net.Conn)) {
	if proxyPending.Add(1) > proxyPendingMax {
		proxyPending.Add(-1)
		_ = conn.Close()
		return
	}
	go func() {
		defer proxyPending.Add(-1)
		defer recoverConnPanic(conn)
		wrapped, err := readProxyHeader(conn)
		if err != nil {
			proxyHeaderErrors.Add(1)
			_ = conn.Close()
			return
		}
		if denyBySourceRules(wrapped) {
			_ = wrapped.Close()
			return
		}
		guardConnHandler(wrapped, handle)
	}()
}

// readProxyHeader 读 PROXY 头并返回按真实来源地址说话的连接。没带头时返回原连接本身的包装（来源仍是入口）。
func readProxyHeader(conn net.Conn) (net.Conn, error) {
	_ = conn.SetReadDeadline(time.Now().Add(proxyHeaderTimeout))
	r := bufio.NewReaderSize(conn, 4096)
	h, err := proxyproto.Read(r)
	_ = conn.SetReadDeadline(time.Time{})
	pc := &proxyConn{Conn: conn, r: r, remote: conn.RemoteAddr()}
	switch {
	case errors.Is(err, proxyproto.ErrNoProxyProtocol):
		if n := proxyMissingLog.Add(1); n == 1 || n%1000 == 0 {
			slog.Warn("可信前置的连接没带 PROXY 头，按前置自己的地址服务", "累计", n)
		}
		return pc, nil
	case err != nil:
		return nil, err
	}
	// LOCAL 命令是前置自己发起的连接（健康检查），没有客户端地址；UNIX 等非 IP 族也当没有。
	if h.Command.IsProxy() {
		if src, ok := h.SourceAddr.(*net.TCPAddr); ok && src != nil && len(src.IP) > 0 {
			pc.remote = src
		}
	}
	return pc, nil
}

// proxyConn 是读过 PROXY 头的连接：Read 先把 bufio 里多读的字节吐完，RemoteAddr 是真实客户端地址。
type proxyConn struct {
	net.Conn
	r      *bufio.Reader
	remote net.Addr
}

func (c *proxyConn) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *proxyConn) RemoteAddr() net.Addr       { return c.remote }

// TransparentConn 让转发在缓冲吐完之后拿到底层裸 TCP 走 splice；还有残留字节时返回 nil（不透明）。
func (c *proxyConn) TransparentConn() net.Conn {
	if c.r.Buffered() != 0 {
		return nil
	}
	return c.Conn
}

// alreadyProxyProcessed 沿 NetConn() 往下找，任何一层是 proxyConn 就说明这条连接已经读过（或确认没有）PROXY 头。
func alreadyProxyProcessed(conn net.Conn) bool {
	for i := 0; conn != nil && i < 8; i++ {
		if _, ok := conn.(*proxyConn); ok {
			return true
		}
		nc, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			return false
		}
		conn = nc.NetConn()
	}
	return false
}
