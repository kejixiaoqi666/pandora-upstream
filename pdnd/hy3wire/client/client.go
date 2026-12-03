// Package hy3client 是 HY3 的参考客户端：节点端的端到端测试、pandora-hy3-probe
// 验收命令用它，专属客户端的内核照它接入（线格式与编解码都在上一级 hy3wire）。
//
// 只用 quic-go 与 http3 的公开接口，不依赖 sing-quic：节点端生产代码不许链它
// （见 pdnd-build-boundary 规则）。HY2 的线格式（认证、TCP 请求、UDP 消息）照
// apernet/hysteria 的协议文档写。
package hy3client

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/aegispanel/nodeagent/internal/nativewire/dgram"
	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
)

// HY2 认证（apernet/hysteria core/internal/protocol/http.go）。
const (
	authHost        = "hysteria"
	authPath        = "/auth"
	headerAuth      = "Hysteria-Auth"
	headerCCRX      = "Hysteria-CC-RX"
	headerPadding   = "Hysteria-Padding"
	headerUDP       = "Hysteria-UDP"
	statusAuthOK    = 233
	handshakeExpiry = 15 * time.Second
)

// Options 是一次连接的参数。
type Options struct {
	// Server 是 host:port。
	Server   string
	Password string
	// Obfs2Password 非空时整条连接走 obfs2（节点要配 obfs.type=obfs2）。
	Obfs2Password string
	TLS           *tls.Config
	// Caps 是客户端声明的 HY3 能力；0 表示当成普通 HY2 客户端。
	Caps hy3wire.Capability
	// RxBPS 是客户端声明的下行带宽（bps），0 让服务端用 BBR。
	RxBPS uint64
	// FECGroup 是要求的 FEC 组大小（声明了 fec 才用；0 用缺省）。
	FECGroup int
	// MPRedundant 为真时请求冗余多路径（声明了 mp 才用）。
	MPRedundant bool
	// TCPFallback 为真时不走 UDP：连 Server 的 TCP，TLS 之后发前言，QUIC 包装在 TCP 里
	// （节点要开 tcp-fallback）。这时 Obfs2Password 不用（外面已经是 TLS）。
	TCPFallback bool
	// PacketConn 给测试与回落路径换底层连接；nil 时按 Server 新开 UDP socket。
	PacketConn net.PacketConn
	// RemoteAddr 与 PacketConn 一起给：底层连接上对端的地址。
	RemoteAddr net.Addr
	// OpenPacket 创建并交出由 Client 拥有的上游包连接，供平台绑定网卡/protect。
	OpenPacket func(context.Context, string) (net.PacketConn, net.Addr, error)
	// DialContext 创建 TCP 回落的上游连接；nil 仅供参考探针使用默认拨号。
	DialContext func(context.Context, string, string) (net.Conn, error)
}

// Client 是一个已认证的 HY3 会话：一条或几条（多路径）QUIC 连接。
type Client struct {
	// Caps 是服务端回的生效能力（交集）。
	Caps hy3wire.Capability
	// AuthHeader 是第一条连接认证响应的完整头。
	AuthHeader http.Header
	udpEnabled bool
	mpToken    string
	redundant  bool

	pathMu sync.Mutex
	paths  []*path

	udpMu      sync.Mutex
	udpNextID  uint32
	udpByID    map[uint32]*UDPSession
	closedOnce sync.Once
	closed     chan struct{}
}

// path 是一条 QUIC 连接。
type path struct {
	conn      *quic.Conn
	pc        net.PacketConn
	ownPC     bool
	fecEnc    *hy3wire.FECEncoder
	fecDec    *hy3wire.FECDecoder
	limit     dgram.Limit
	closeOnce sync.Once
	sender    *datagramSender
}

// ErrAuthFailed 表示服务端没回 233（口令不对时服务端按伪装站点回 404）。
var ErrAuthFailed = errors.New("hy3: authentication failed")

// Dial 建第一条连接并完成认证。
func Dial(ctx context.Context, opts Options) (*Client, error) {
	if opts.TLS == nil || opts.Password == "" {
		return nil, errors.New("hy3: TLS and credential are required")
	}
	c := &Client{udpByID: make(map[uint32]*UDPSession), closed: make(chan struct{})}
	p, header, err := c.dialPath(ctx, opts, "")
	if err != nil {
		return nil, err
	}
	c.AuthHeader = header
	c.Caps = hy3wire.ParseCaps(header.Get(hy3wire.HeaderCaps))
	c.udpEnabled, _ = strconv.ParseBool(header.Get(headerUDP))
	if c.Caps.Has(hy3wire.CapMultipath) {
		c.mpToken = header.Get(hy3wire.HeaderSession)
		c.redundant = header.Get(hy3wire.HeaderMP) == hy3wire.MPRedundant
	}
	c.addPath(p)
	return c, nil
}

// AddPath 经另一条路径（opts 里另给底层连接或地址）再连一次并并进同一个会话组。
// 要第一条连接协商出 mp。
func (c *Client) AddPath(ctx context.Context, opts Options) error {
	if opts.TLS == nil || opts.Password == "" {
		return errors.New("hy3: TLS and credential are required")
	}
	if c.mpToken == "" {
		return errors.New("hy3: multipath not negotiated")
	}
	p, header, err := c.dialPath(ctx, opts, c.mpToken)
	if err != nil {
		return err
	}
	if header.Get(hy3wire.HeaderSession) != c.mpToken {
		p.close()
		return errors.New("hy3: server did not join the path to the group")
	}
	if !c.addPath(p) {
		return net.ErrClosed
	}
	return nil
}

func (c *Client) addPath(p *path) bool {
	c.pathMu.Lock()
	select {
	case <-c.closed:
		c.pathMu.Unlock()
		p.close()
		return false
	default:
	}
	c.paths = append(c.paths, p)
	c.pathMu.Unlock()
	go c.receiveLoop(p)
	go func() {
		<-p.conn.Context().Done()
		p.close()
		c.pathMu.Lock()
		alive := false
		for _, current := range c.paths {
			alive = alive || current.conn.Context().Err() == nil
		}
		if !alive {
			c.closedOnce.Do(func() { close(c.closed) })
		}
		c.pathMu.Unlock()
	}()
	return true
}

func (c *Client) dialPath(ctx context.Context, opts Options, join string) (*path, http.Header, error) {
	pc, remote, own, err := openPacketConn(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	conn, err := dialQUIC(ctx, pc, remote, opts.TLS)
	if err != nil {
		if own {
			_ = pc.Close()
		}
		return nil, nil, err
	}
	p := &path{conn: conn, pc: pc, ownPC: own}
	header, err := authenticate(ctx, conn, opts, join)
	if err != nil {
		p.close()
		return nil, nil, err
	}
	if hy3wire.ParseCaps(header.Get(hy3wire.HeaderCaps)).Has(hy3wire.CapFEC) {
		k := hy3wire.ParseFECParam(header.Get(hy3wire.HeaderFEC))
		p.fecEnc = hy3wire.NewFECEncoder(k, conn.SendDatagram)
		p.fecDec = &hy3wire.FECDecoder{}
	}
	send := conn.SendDatagram
	if p.fecEnc != nil {
		send = p.fecEnc.Send
	}
	p.sender = newDatagramSender(send)
	return p, header, nil
}

// openTCPFallback 连 TCP、做 TLS（ALPN 按普通浏览器给 h2 / http/1.1）、发前言。
func openTCPFallback(ctx context.Context, opts Options) (net.PacketConn, net.Addr, error) {
	dial := opts.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	raw, err := dial(ctx, "tcp", opts.Server)
	if err != nil {
		return nil, nil, err
	}
	// TLS 完成后的前言写入也必须受取消和握手期限约束。
	deadline := time.Now().Add(handshakeExpiry)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = raw.SetDeadline(deadline)
	cancelDone := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() { _ = raw.SetDeadline(time.Now()); close(cancelDone) })
	defer func() {
		if !stopCancel() {
			<-cancelDone
		}
		_ = raw.SetDeadline(time.Time{})
	}()
	tlsConf := opts.TLS.Clone()
	tlsConf.NextProtos = []string{"h2", "http/1.1"}
	conn := tls.Client(raw, tlsConf)
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, nil, err
	}
	if _, err := conn.Write([]byte(hy3wire.TCPPreface)); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return hy3wire.NewStreamPacketConn(conn), conn.RemoteAddr(), nil
}

func openPacketConn(ctx context.Context, opts Options) (net.PacketConn, net.Addr, bool, error) {
	if opts.TCPFallback {
		pc, remote, err := openTCPFallback(ctx, opts)
		return pc, remote, true, err
	}
	pc, remote, own := opts.PacketConn, opts.RemoteAddr, false
	if pc == nil && opts.OpenPacket != nil {
		var err error
		pc, remote, err = opts.OpenPacket(ctx, opts.Server)
		if err != nil {
			return nil, nil, false, err
		}
		if pc == nil {
			return nil, nil, false, errors.New("hy3: packet provider returned no connection")
		}
		own = true
	}
	if pc != nil && remote == nil {
		if own {
			_ = pc.Close()
		}
		return nil, nil, false, errors.New("hy3: missing packet peer")
	}
	if pc == nil {
		addr, err := net.ResolveUDPAddr("udp", opts.Server)
		if err != nil {
			return nil, nil, false, err
		}
		udp, err := net.ListenUDP("udp", nil)
		if err != nil {
			return nil, nil, false, err
		}
		pc, remote, own = udp, addr, true
	}
	if opts.Obfs2Password != "" {
		obfs, err := hy3wire.NewObfs2(opts.Obfs2Password)
		if err != nil {
			if own {
				_ = pc.Close()
			}
			return nil, nil, false, err
		}
		pc = hy3wire.NewObfs2Conn(pc, obfs, nil)
	}
	return pc, remote, own, nil
}

func dialQUIC(ctx context.Context, pc net.PacketConn, remote net.Addr, base *tls.Config) (*quic.Conn, error) {
	tlsConf := base.Clone()
	if len(tlsConf.NextProtos) == 0 {
		tlsConf.NextProtos = []string{http3.NextProtoH3}
	}
	return quic.Dial(ctx, pc, remote, tlsConf, &quic.Config{
		EnableDatagrams: true,
		MaxIdleTimeout:  30 * time.Second,
		KeepAlivePeriod: 10 * time.Second,
	})
}

func authenticate(ctx context.Context, conn *quic.Conn, opts Options, join string) (http.Header, error) {
	req := &http.Request{
		Method: http.MethodPost,
		URL:    &url.URL{Scheme: "https", Host: authHost, Path: authPath},
		Header: make(http.Header),
	}
	req.Header.Set(headerAuth, opts.Password)
	req.Header.Set(headerCCRX, strconv.FormatUint(opts.RxBPS, 10))
	req.Header.Set(headerPadding, "0")
	if opts.Caps != 0 {
		req.Header.Set(hy3wire.HeaderCaps, opts.Caps.String())
	}
	if opts.Caps.Has(hy3wire.CapFEC) && opts.FECGroup > 0 {
		req.Header.Set(hy3wire.HeaderFEC, hy3wire.FormatFECParam(opts.FECGroup))
	}
	if opts.Caps.Has(hy3wire.CapMultipath) {
		if join != "" {
			req.Header.Set(hy3wire.HeaderJoin, join)
		}
		if opts.MPRedundant {
			req.Header.Set(hy3wire.HeaderMP, hy3wire.MPRedundant)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeExpiry)
	defer cancel()
	resp, err := (&http3.Transport{}).NewClientConn(conn).RoundTrip(req.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != statusAuthOK {
		return nil, fmt.Errorf("%w: status %d", ErrAuthFailed, resp.StatusCode)
	}
	return resp.Header, nil
}

// livePaths 返回还活着的连接（第一条在前）。
func (c *Client) livePaths() []*path {
	c.pathMu.Lock()
	defer c.pathMu.Unlock()
	out := make([]*path, 0, len(c.paths))
	for _, p := range c.paths {
		if p.conn.Context().Err() == nil {
			out = append(out, p)
		}
	}
	return out
}

// QUIC 返回第 i 条连接（测试看统计、模拟断线用）。
func (c *Client) QUIC(i int) *quic.Conn {
	c.pathMu.Lock()
	defer c.pathMu.Unlock()
	return c.paths[i].conn
}

// PortPool 返回服务端下发的端口池（协商了 portpool 才有）。
func (c *Client) PortPool() ([]uint16, time.Duration, error) {
	return hy3wire.ParsePortPool(c.AuthHeader.Get(hy3wire.HeaderPortPool))
}

// FECRecovered 返回各连接上靠 FEC 恢复的下行包数之和（读的时候不加锁，只给测试用）。
func (c *Client) FECRecovered() uint64 {
	var n uint64
	for _, p := range c.livePaths() {
		if p.fecDec != nil {
			n += p.fecDec.Recovered()
		}
	}
	return n
}

func (p *path) close() {
	p.closeOnce.Do(func() {
		// 先打断阻塞的 DATAGRAM 发送，再等 FEC 锁，避免关闭与冲刷互等。
		_ = p.conn.CloseWithError(0, "")
		if p.sender != nil {
			p.sender.Close()
		}
		if p.fecEnc != nil {
			p.fecEnc.Close()
		}
		if p.ownPC {
			_ = p.pc.Close()
		}
	})
}

// Close 关掉全部连接。
func (c *Client) Close() error {
	c.pathMu.Lock()
	c.closedOnce.Do(func() { close(c.closed) })
	paths := append([]*path(nil), c.paths...)
	c.pathMu.Unlock()
	for _, p := range paths {
		p.close()
	}
	return nil
}

// Closed 返回连接关闭通知 channel。
func (c *Client) Closed() <-chan struct{} {
	return c.closed
}
