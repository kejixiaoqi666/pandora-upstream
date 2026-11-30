package kernel

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/aegispanel/nodeagent/kernel/base"
)

// HY3 tcp-fallback 的 TCP 入口（线格式见 hy3wire/tcpframe.go）：同端口听 TCP，TLS 1.3
// （与 QUIC 同一张证书，ALPN 按普通 Web 站点给 h2 / http/1.1）之后读 8 字节前言，
// 对上了就把这条连接交给汇聚连接，QUIC 包进同一个服务端；对不上按普通 HTTPS 站点
// 回中性 404（serveFallbackHTTP），与 Trojan 等入站认证失败的回落同一套。

var errHY3TCPPreface = errors.New("hysteria2 tcp-fallback: not an hy3 client")

// TCP 回落连接的名额：一个入站 1024 条，同一来源（IPv4 地址、IPv6 /64）16 条，满了拒新。
// 前言是公开的固定串，TCP 这一层看不到 QUIC 里的认证结果，连接从 accept 起占名额到断开，所以不踢最老的
// （会踢掉正常会话）。每条常驻约 100KB（64KB 读缓冲加 TLS），上限约 100MB。
const (
	hy3TCPFallbackMax       = 1024
	hy3TCPFallbackPerSource = 16
)

// startTCPFallback 绑 TCP 端口、把汇聚连接交给服务端，起接客循环。失败时什么都不留。
func (a *hysteria2Adapter) startTCPFallback(ctx context.Context, listen string, port int, stdTLS *tls.Config) error {
	ln, err := net.Listen("tcp", net.JoinHostPort(listen, strconv.Itoa(port)))
	if err != nil {
		return &PortInUseError{Port: port, L4: "tcp", Err: err}
	}
	// 单独一份 TLS 配置：QUIC 那份的 ALPN 已被设成 h3，TCP 这边要按普通 Web 站点给
	// h2 / http/1.1（inboundWebALPNConfig 补）。证书来源相同。
	stdTLS = &tls.Config{GetCertificate: stdTLS.GetCertificate, MinVersion: tls.VersionTLS13}
	mux := hy3wire.NewTCPPacketMux(ln.Addr())
	if err := a.service.ServeTCPFallback(mux); err != nil {
		_ = ln.Close()
		_ = mux.Close()
		return err
	}
	a.mu.Lock()
	a.tcpListener, a.tcpMux = ln, mux
	a.mu.Unlock()
	slots := newSourceSlots(fixedSlotLimits(hy3TCPFallbackMax, hy3TCPFallbackPerSource), nil)
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		runAcceptLoop(ctx.Done(), ln.Accept, func(conn net.Conn) {
			slot, ok := slots.tryRegister(conn)
			if !ok {
				_ = conn.Close()
				return
			}
			a.wg.Add(1)
			goGuardedConn(conn, func() {
				defer a.wg.Done()
				defer slots.unregister(slot)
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
