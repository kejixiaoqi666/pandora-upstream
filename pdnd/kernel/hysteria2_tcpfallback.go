package kernel

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/kernel/base"
)

// HY3 tcp-fallback 的 TCP 入口（线格式见 hy3wire/tcpframe.go）：同端口听 TCP，TLS 1.3
// （与 QUIC 同一张证书，ALPN 按普通 Web 站点给 h2 / http/1.1）之后读 8 字节前言，
// 对上了就把这条连接交给汇聚连接，QUIC 包进同一个服务端；对不上按普通 HTTPS 站点
// 回中性 404（serveFallbackHTTP），与 Trojan 等入站认证失败的回落同一套。

var errHY3TCPPreface = errors.New("hysteria2 tcp-fallback: not an hy3 client")

// TCP 回落连接分认证前、认证后两段计名额：
//   - 认证前（accept 到 QUIC 之上的 Hysteria 认证成功）：一个入站 1024 条、同一来源（IPv4 地址、IPv6 /64）16 条，
//     满了踢最老的。前言是公开的固定串、TLS 不要凭据，拒新的话不带凭据的人就能把入口占满；正常客户端握手、
//     认证几个往返就完成，被踢之前早已挪出去。
//   - 认证后：hysteria2 服务认证成功时回调（ServeTCPFallback 的 authenticated），这条连接挪出认证前名册，
//     改按用户计，每用户至多 hy3TCPFallbackPerUser 条，多出的当场关掉。
//
// 每条常驻约 100KB（64KB 读缓冲加 TLS）。
const (
	hy3TCPFallbackMax       = 1024
	hy3TCPFallbackPerSource = 16
	hy3TCPFallbackPerUser   = 16
)

// hy3TCPFallbackConns 按对端地址记着在服务的回落连接，认证回调据此找到连接。
type hy3TCPFallbackConns struct {
	preauth *sourceSlots
	mu      sync.Mutex
	byAddr  map[string]*hy3TCPFallbackConn
	perUser map[int]int
}

type hy3TCPFallbackConn struct {
	conn   net.Conn
	slot   *slotEntry
	user   int
	authed bool
}

func newHY3TCPFallbackConns() *hy3TCPFallbackConns {
	return &hy3TCPFallbackConns{preauth: newSourceSlots(fixedSlotLimits(hy3TCPFallbackMax, hy3TCPFallbackPerSource), nil),
		byAddr: make(map[string]*hy3TCPFallbackConn), perUser: make(map[int]int)}
}

// add 登记一条刚 accept 的连接，占认证前名额（满了踢最老的）；返回的 done 在连接结束时调用。
func (c *hy3TCPFallbackConns) add(conn net.Conn) (done func()) {
	slot, _ := c.preauth.register(conn)
	entry := &hy3TCPFallbackConn{conn: conn, slot: slot}
	key := conn.RemoteAddr().String()
	c.mu.Lock()
	c.byAddr[key] = entry
	c.mu.Unlock()
	return func() {
		c.preauth.unregister(slot)
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.byAddr[key] == entry {
			delete(c.byAddr, key)
		}
		if entry.authed {
			if c.perUser[entry.user]--; c.perUser[entry.user] <= 0 {
				delete(c.perUser, entry.user)
			}
		}
	}
}

// authenticated 是 hysteria2 服务的认证回调：把连接挪出认证前名册、按用户计；这个用户已满时关掉它。
func (c *hy3TCPFallbackConns) authenticated(remote net.Addr, user int) {
	c.mu.Lock()
	entry := c.byAddr[remote.String()]
	if entry == nil || entry.authed {
		c.mu.Unlock()
		return
	}
	if c.perUser[user] >= hy3TCPFallbackPerUser {
		c.mu.Unlock()
		_ = entry.conn.Close()
		return
	}
	entry.authed, entry.user = true, user
	c.perUser[user]++
	c.mu.Unlock()
	c.preauth.unregister(entry.slot)
}

// startTCPFallback 绑 TCP 端口、把汇聚连接交给服务端，起接客循环。失败时什么都不留。
func (a *hysteria2Adapter) startTCPFallback(ctx context.Context, listen string, port int, stdTLS *tls.Config) error {
	ln, err := handoff.Listen("tcp", net.JoinHostPort(listen, strconv.Itoa(port)))
	if err != nil {
		return &PortInUseError{Port: port, L4: "tcp", Err: err}
	}
	// 单独一份 TLS 配置：QUIC 那份的 ALPN 已被设成 h3，TCP 这边要按普通 Web 站点给
	// h2 / http/1.1（inboundWebALPNConfig 补）。证书来源相同。
	stdTLS = &tls.Config{GetCertificate: stdTLS.GetCertificate, MinVersion: tls.VersionTLS13}
	mux := hy3wire.NewTCPPacketMux(ln.Addr())
	conns := newHY3TCPFallbackConns()
	if err := a.service.ServeTCPFallback(mux, conns.authenticated); err != nil {
		_ = ln.Close()
		_ = mux.Close()
		return err
	}
	a.mu.Lock()
	a.tcpListener, a.tcpMux = ln, mux
	a.mu.Unlock()
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		runAcceptLoop(ctx.Done(), ln.Accept, func(conn net.Conn) {
			done := conns.add(conn)
			a.wg.Add(1)
			goGuardedConn(conn, func() {
				defer a.wg.Done()
				defer done()
				a.serveTCPFallback(ctx, conn, mux, stdTLS)
			})
		})
	}()
	return nil
}

func (a *hysteria2Adapter) serveTCPFallback(ctx context.Context, conn net.Conn, mux *hy3wire.TCPPacketMux, stdTLS *tls.Config) {
	tlsConn, err := serverTLSHandshake(ctx, conn, stdTLS, inboundHandshakeTimeout)
	if err != nil {
		_ = conn.Close()
		a.connErr.addr(StageTLSHandshake, conn.RemoteAddr(), err)
		return
	}
	reader := bufio.NewReaderSize(tlsConn, 64<<10)
	var preface [len(hy3wire.TCPPreface)]byte
	_ = tlsConn.SetReadDeadline(time.Now().Add(inboundHandshakeTimeout))
	n, err := io.ReadFull(reader, preface[:])
	_ = tlsConn.SetReadDeadline(time.Time{})
	if err != nil || string(preface[:]) != hy3wire.TCPPreface {
		a.connErr.addr(StageSession, conn.RemoteAddr(), base.MarkConnError(base.ConnErrProtocol, errHY3TCPPreface))
		if err == nil && acquireProbeFallbackSlot() {
			// 浏览器、扫描器：已读的字节连同后面缓冲的一起交给中性站点。
			buffered, _ := reader.Peek(reader.Buffered())
			prefix := append(append([]byte(nil), preface[:n]...), buffered...)
			_, _ = reader.Discard(len(buffered))
			h2 := tlsConn.ConnectionState().NegotiatedProtocol == "h2"
			serveFallbackHTTP(tlsConn, prefix, h2, neutralHTTPHandler)
			releaseProbeFallbackSlot()
		}
		_ = tlsConn.Close()
		return
	}
	mux.Serve(tlsConn, reader)
}
