package outbound

import (
	"context"
	"io"
	"net"
	"os"
	"sync"
	"time"

	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
	M "github.com/sagernet/sing/common/metadata"
)

type hy3Packet struct {
	session  *hy3client.UDPSession
	ctx      context.Context
	cancel   context.CancelFunc
	once     sync.Once
	mu       sync.Mutex
	deadline time.Time
	changed  chan struct{}
	packets  chan hy3client.UDPPacket
	done     chan struct{}
	err      error
}

func newHY3Packet(ctx context.Context, s *hy3client.UDPSession) *hy3Packet {
	ctx, cancel := context.WithCancel(ctx)
	p := &hy3Packet{session: s, ctx: ctx, cancel: cancel, changed: make(chan struct{}), packets: make(chan hy3client.UDPPacket, 16), done: make(chan struct{})}
	go func() {
		defer close(p.done)
		defer s.Close()
		for {
			pkt, err := s.ReadFrom(ctx)
			if err != nil {
				p.err = err
				return
			}
			select {
			case p.packets <- pkt:
			case <-ctx.Done():
				p.err = net.ErrClosed
				return
			}
		}
	}()
	return p
}

func (p *hy3Packet) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		p.mu.Lock()
		deadline, changed := p.deadline, p.changed
		p.mu.Unlock()
		var timer *time.Timer
		var timeout <-chan time.Time
		if !deadline.IsZero() {
			if !time.Now().Before(deadline) {
				return 0, nil, os.ErrDeadlineExceeded
			}
			timer = time.NewTimer(time.Until(deadline))
			timeout = timer.C
		}
		stop := func() {
			if timer != nil {
				timer.Stop()
			}
		}
		select {
		case <-p.ctx.Done():
			stop()
			return 0, nil, net.ErrClosed
		case <-p.done:
			stop()
			return 0, nil, p.err
		case <-changed:
			stop()
			continue
		case <-timeout:
			return 0, nil, os.ErrDeadlineExceeded
		case pkt := <-p.packets:
			stop()
			if len(pkt.Data) > len(b) {
				return 0, nil, io.ErrShortBuffer
			}
			return copy(b, pkt.Data), M.ParseSocksaddr(pkt.Addr), nil
		}
	}
}
func (p *hy3Packet) WriteTo(b []byte, a net.Addr) (int, error) {
	if p.ctx.Err() != nil {
		return 0, net.ErrClosed
	}
	if a == nil {
		return 0, os.ErrInvalid
	}
	if err := p.session.WriteToContext(p.ctx, b, a.String()); err != nil {
		return 0, err
	}
	return len(b), nil
}
func (p *hy3Packet) Close() error {
	p.once.Do(func() { p.cancel(); _ = p.session.Close() })
	<-p.done
	return nil
}
func (p *hy3Packet) LocalAddr() net.Addr { return &net.UDPAddr{IP: net.IPv4zero} }
func (p *hy3Packet) SetReadDeadline(t time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deadline = t
	close(p.changed)
	p.changed = make(chan struct{})
	return nil
}

// QUIC 的 SendDatagram 暂无每次写入的取消接口；不假装实现写截止。
func (p *hy3Packet) SetWriteDeadline(t time.Time) error {
	if t.IsZero() {
		return nil
	}
	return os.ErrInvalid
}
func (p *hy3Packet) SetDeadline(t time.Time) error {
	if !t.IsZero() {
		return os.ErrInvalid
	}
	return p.SetReadDeadline(t)
}
