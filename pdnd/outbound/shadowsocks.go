package outbound

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	SS "github.com/sagernet/sing-shadowsocks2"
	M "github.com/sagernet/sing/common/metadata"
)

func init() {
	Register("shadowsocks", newShadowsocks)
	Register("ss", newShadowsocks)
}

// shadowsocksOut implements the raw Shadowsocks protocol. SIP003 plugins and
// ShadowTLS are separate transports with their own lifecycle and are rejected
// here until their dedicated outbound implementations are selected explicitly.
type shadowsocksOut struct {
	instanceIdentity
	tag    string
	server M.Socksaddr
	method SS.Method
	dialer Dialer
}

var secureShadowsocksMethods = map[string]bool{
	"aes-128-gcm":                   true,
	"aes-192-gcm":                   true,
	"aes-256-gcm":                   true,
	"chacha20-ietf-poly1305":        true,
	"xchacha20-ietf-poly1305":       true,
	"2022-blake3-aes-128-gcm":       true,
	"2022-blake3-aes-256-gcm":       true,
	"2022-blake3-chacha20-poly1305": true,
	"2022-blake3-chacha8-poly1305":  true,
}

func newShadowsocks(o Options) (Outbound, error) {
	server, err := Server(o.Settings)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	if o.Dialer == nil {
		return nil, fmt.Errorf("出站 %s 没有拨号器", o.Tag)
	}
	if plugin := Str(o.Settings, "plugin"); plugin != "" {
		return nil, fmt.Errorf("出站 %s: Shadowsocks plugin %q 尚未支持", o.Tag, plugin)
	}
	tlsConfig, err := ParseTLS(o.Settings)
	if err != nil {
		return nil, fmt.Errorf("出站 %s: %w", o.Tag, err)
	}
	if tlsConfig.Enabled {
		return nil, fmt.Errorf("出站 %s: 原生 Shadowsocks 不接受 tls；请使用独立 ShadowTLS 出站", o.Tag)
	}

	methodName := strings.ToLower(Str(o.Settings, "method"))
	if !secureShadowsocksMethods[methodName] {
		return nil, fmt.Errorf("出站 %s 的 Shadowsocks 方法 %q 不安全或不受支持；仅允许 AEAD/2022 方法", o.Tag, methodName)
	}
	method, err := SS.CreateMethod(context.Background(), methodName, SS.MethodOptions{
		Password: Str(o.Settings, "password"),
	})
	if err != nil {
		return nil, fmt.Errorf("出站 %s 的 Shadowsocks 方法 %q 无效: %w", o.Tag, methodName, err)
	}
	return &shadowsocksOut{
		tag:    o.Tag,
		server: server,
		method: method,
		dialer: o.Dialer,
	}, nil
}

func (s *shadowsocksOut) Tag() string  { return s.tag }
func (s *shadowsocksOut) Type() string { return "shadowsocks" }
func (s *shadowsocksOut) Close() error { return nil }

func (s *shadowsocksOut) DialTCP(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
	conn, err := s.dialer.DialContext(ctx, "tcp", s.server)
	if err != nil {
		return nil, fmt.Errorf("连接 Shadowsocks 上游: %w", err)
	}
	return newShadowsocksEarlyConn(s.method.DialEarlyConn(conn, destination)), nil
}

// ssFirstPayloadWait 是握手请求等第一段上行数据的最长时间。等到了就把它和请求头合成一个包发出去
// （不单发一个只有请求头的包）；等不到说明是目标先说话的协议（SMTP、FTP、MySQL 的问候），
// 补发一个不带数据的握手请求，落地才会去连目标。sing-box 等 300 毫秒，shadowsocks-rust 等 500 毫秒。
const ssFirstPayloadWait = 300 * time.Millisecond

// shadowsocksEarlyConn 把 sing-shadowsocks2 的懒握手连接包成经得起转发用法的 net.Conn：
// 一个 goroutine 读、另一个 goroutine 写，谁先谁后都行。
//
// 懒握手连接在第一次 Write 时才发请求头，并要求调用方在第一次 Write 返回之前不读
// （sing 的 EarlyConn 约定）：SS2022 的客户端在第一次 Write 里记下请求 salt，第一次 Read 核对
// 响应里回显的 salt，两边没有同步。转发是两个方向同时开工的，所以由这里保证：握手请求写完之前
// Read 不往下走；迟迟没有上行数据时由 Read 这边补发握手请求。
type shadowsocksEarlyConn struct {
	net.Conn
	handshake sync.Mutex    // 握手请求只发一次：第一次 Write 与 Read 的补发抢这把锁
	sent      chan struct{} // 握手请求写完（成败都算）后关闭
	closed    chan struct{} // Close 后关闭，叫醒还在等握手的 Read
	closeOnce sync.Once
}

func newShadowsocksEarlyConn(conn net.Conn) *shadowsocksEarlyConn {
	return &shadowsocksEarlyConn{Conn: conn, sent: make(chan struct{}), closed: make(chan struct{})}
}

// sendHandshake 发握手请求，p 作为首段数据跟在请求头后面。已经发过就什么都不做，first 为 false。
func (c *shadowsocksEarlyConn) sendHandshake(p []byte) (n int, first bool, err error) {
	c.handshake.Lock()
	defer c.handshake.Unlock()
	select {
	case <-c.sent:
		return 0, false, nil
	default:
	}
	n, err = c.Conn.Write(p)
	close(c.sent)
	return n, true, err
}

func (c *shadowsocksEarlyConn) Write(p []byte) (int, error) {
	select {
	case <-c.sent:
	default:
		if n, first, err := c.sendHandshake(p); first {
			return n, err
		}
	}
	return c.Conn.Write(p)
}

func (c *shadowsocksEarlyConn) Read(p []byte) (int, error) {
	select {
	case <-c.sent:
	default:
		timer := time.NewTimer(ssFirstPayloadWait)
		select {
		case <-c.sent:
		case <-c.closed:
		case <-timer.C:
			// 握手请求发不出去时底层连接已经坏了，下面的 Read 会把错误报出来。
			_, _, _ = c.sendHandshake(nil)
		}
		timer.Stop()
	}
	return c.Conn.Read(p)
}

func (c *shadowsocksEarlyConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func (s *shadowsocksOut) ListenUDP(ctx context.Context, _ M.Socksaddr) (net.PacketConn, error) {
	conn, err := s.dialer.DialContext(ctx, "udp", s.server)
	if err != nil {
		return nil, fmt.Errorf("连接 Shadowsocks UDP 上游: %w", err)
	}
	return s.method.DialPacketConn(conn), nil
}
