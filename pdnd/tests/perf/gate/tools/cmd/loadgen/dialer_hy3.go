package main

import (
	"context"
	"crypto/tls"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/hy3wire"
	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
	"github.com/aegispanel/nodeagent/perfgate/internal/profile"
)

// hy3Dialer 用 HY3 参考客户端（pdnd/hy3wire/client）连 hy2 入站：节点开了 obfs2
// 或 fec 时 sing-quic 客户端用不了（obfs2 连不上，fec 不会协商）。连接懒建、复用，
// 与 sing-quic 客户端同口径。
type hy3Dialer struct {
	opts hy3client.Options
	mu   sync.Mutex
	c    *hy3client.Client
}

func newHy3Dialer(p *profile.Profile, base *tls.Config, node string, port uint16, user profile.User) (Dialer, error) {
	opts := hy3client.Options{
		Server:   net.JoinHostPort(node, strconv.Itoa(int(port))),
		Password: user.UUID,
		TLS:      base.Clone(),
	}
	if p.Hy2Obfs == 2 {
		opts.Obfs2Password = profile.Hy2ObfsPassword
		opts.Caps |= hy3wire.CapObfs2
	}
	if p.Hy3FEC > 0 {
		opts.Caps |= hy3wire.CapFEC
		opts.FECGroup = p.Hy3FEC
	}
	return &hy3Dialer{opts: opts}, nil
}

func (d *hy3Dialer) client(ctx context.Context) (*hy3client.Client, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.c != nil {
		return d.c, nil
	}
	c, err := hy3client.Dial(ctx, d.opts)
	if err != nil {
		return nil, err
	}
	d.c = c
	return c, nil
}

func (d *hy3Dialer) DialTCP(ctx context.Context, dest string) (net.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := d.client(dialCtx)
	if err != nil {
		return nil, err
	}
	return c.DialTCP(dialCtx, dest)
}

func (d *hy3Dialer) ListenUDP(ctx context.Context) (net.PacketConn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := d.client(dialCtx)
	if err != nil {
		return nil, err
	}
	s, err := c.ListenUDP()
	if err != nil {
		return nil, err
	}
	return newHy3PacketConn(s), nil
}

func (d *hy3Dialer) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.c != nil {
		_ = d.c.Close()
		d.c = nil
	}
	return nil
}

// hy3PacketConn 把 UDPSession 包成 net.PacketConn（udp.go 只用 ReadFrom / WriteTo / Close）。
type hy3PacketConn struct {
	s      *hy3client.UDPSession
	ctx    context.Context
	cancel context.CancelFunc
}

func newHy3PacketConn(s *hy3client.UDPSession) *hy3PacketConn {
	ctx, cancel := context.WithCancel(context.Background())
	return &hy3PacketConn{s: s, ctx: ctx, cancel: cancel}
}

func (c *hy3PacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	pkt, err := c.s.ReadFrom(c.ctx)
	if err != nil {
		return 0, nil, err
	}
	addr, _ := net.ResolveUDPAddr("udp", pkt.Addr)
	return copy(p, pkt.Data), addr, nil
}

func (c *hy3PacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if err := c.s.WriteTo(p, addr.String()); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *hy3PacketConn) Close() error {
	c.cancel()
	return c.s.Close()
}

func (c *hy3PacketConn) LocalAddr() net.Addr              { return &net.UDPAddr{} }
func (c *hy3PacketConn) SetDeadline(time.Time) error      { return os.ErrNoDeadline }
func (c *hy3PacketConn) SetReadDeadline(time.Time) error  { return os.ErrNoDeadline }
func (c *hy3PacketConn) SetWriteDeadline(time.Time) error { return os.ErrNoDeadline }
