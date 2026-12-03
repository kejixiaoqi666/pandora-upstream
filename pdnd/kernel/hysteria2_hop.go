package kernel

import (
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxNativeHopPorts = 64
	hopPacketChanCap  = 2048
	maxHopRoutes      = 8192
)

var hopBufferPool = sync.Pool{
	New: func() any {
		b := make([]byte, 65535)
		return &b
	},
}

// parseHysteria2HopPorts 从 hop_ports 字符串解析出待监听的端口切片（已排除主端口并去重）。
// 支持单个端口、逗号分隔及短横线区间（如 "20000-20010,20020"）。
func parseHysteria2HopPorts(raw string, mainPort int) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[int]bool)
	var ports []int

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if startStr, endStr, found := strings.Cut(part, "-"); found {
			start, err1 := strconv.Atoi(strings.TrimSpace(startStr))
			end, err2 := strconv.Atoi(strings.TrimSpace(endStr))
			if err1 != nil || err2 != nil || start < 1 || start > 65535 || end < 1 || end > 65535 || start > end {
				return nil, errors.New("invalid port range in hop_ports")
			}
			if end-start > 50000 {
				return nil, errors.New("hop_ports range too large")
			}
			for p := start; p <= end; p++ {
				if p != mainPort && !seen[p] {
					seen[p] = true
					ports = append(ports, p)
					if len(ports) > maxNativeHopPorts {
						return nil, errors.New("hop_ports exceeds maximum of 64 ports")
					}
				}
			}
		} else {
			p, err := strconv.Atoi(part)
			if err != nil || p < 1 || p > 65535 {
				return nil, errors.New("invalid port in hop_ports")
			}
			if p != mainPort && !seen[p] {
				seen[p] = true
				ports = append(ports, p)
				if len(ports) > maxNativeHopPorts {
					return nil, errors.New("hop_ports exceeds maximum of 64 ports")
				}
			}
		}
	}
	return ports, nil
}

// hopReadDeadline 是聚合连接的读截止：底层读循环持续收包，截止只约束取包的调用者，
// 避免过期后读循环空转。
type hopReadDeadline struct {
	mu      sync.Mutex
	at      time.Time
	changed chan struct{}
}

func newHopReadDeadline() hopReadDeadline {
	return hopReadDeadline{changed: make(chan struct{})}
}

func (d *hopReadDeadline) set(t time.Time) {
	d.mu.Lock()
	d.at = t
	close(d.changed)
	d.changed = make(chan struct{})
	d.mu.Unlock()
}

// hopReceive 从 ch 取一个包，遵守读截止（期间截止被延后、清除都会重新判定）；done 关闭时返回 net.ErrClosed。
func hopReceive[T any](d *hopReadDeadline, ch <-chan T, done <-chan struct{}) (T, error) {
	var zero T
	for {
		d.mu.Lock()
		deadline, changed := d.at, d.changed
		d.mu.Unlock()
		var timeout <-chan time.Time
		var timer *time.Timer
		if !deadline.IsZero() {
			if !time.Now().Before(deadline) {
				return zero, os.ErrDeadlineExceeded
			}
			timer = time.NewTimer(time.Until(deadline))
			timeout = timer.C
		}
		select {
		case v := <-ch:
			if timer != nil {
				timer.Stop()
			}
			return v, nil
		case <-done:
			if timer != nil {
				timer.Stop()
			}
			return zero, net.ErrClosed
		case <-changed:
			if timer != nil {
				timer.Stop()
			}
		case <-timeout:
			// 截止可能刚被延后或清除，重新读取后再判定。
		}
	}
}

// hopRoutes 记「客户端地址 → 最近收到它的包的本地 socket」，回包按它选端口、未知地址走主端口。
// 只在包交给 QUIC 时更新；到达上限淘汰一半条目，避免新连接无法记录。
type hopRoutes[K comparable, V comparable] struct {
	mu sync.RWMutex
	m  map[K]V
}

func (r *hopRoutes[K, V]) remember(k K, v V) {
	r.mu.RLock()
	cur, ok := r.m[k]
	r.mu.RUnlock()
	if ok && cur == v {
		return
	}
	r.mu.Lock()
	if r.m == nil {
		r.m = make(map[K]V)
	}
	if len(r.m) >= maxHopRoutes {
		dropCount := maxHopRoutes / 2
		for key := range r.m {
			delete(r.m, key)
			dropCount--
			if dropCount <= 0 {
				break
			}
		}
	}
	r.m[k] = v
	r.mu.Unlock()
}

func (r *hopRoutes[K, V]) lookup(k K) (V, bool) {
	r.mu.RLock()
	v, ok := r.m[k]
	r.mu.RUnlock()
	return v, ok
}

type hopPacket struct {
	payload []byte
	addr    net.Addr
	conn    net.PacketConn
}

// hysteria2HopPacketConn 是逐包的聚合实现：只提供 net.PacketConn，quic-go 逐包收发。
// Linux 上的裸 UDP socket 用 hysteria2HopBatchConn（批量收、GSO），其余情况用它。
type hysteria2HopPacketConn struct {
	mainConn   net.PacketConn
	extraConns []net.PacketConn
	readCh     chan hopPacket
	done       chan struct{}
	closeOnce  sync.Once
	deadline   hopReadDeadline
	routes     hopRoutes[string, net.PacketConn]
}

func newHysteria2HopGenericConn(mainConn net.PacketConn, extraConns []net.PacketConn) *hysteria2HopPacketConn {
	c := &hysteria2HopPacketConn{
		mainConn:   mainConn,
		extraConns: extraConns,
		readCh:     make(chan hopPacket, hopPacketChanCap),
		done:       make(chan struct{}),
		deadline:   newHopReadDeadline(),
	}
	all := append([]net.PacketConn{mainConn}, extraConns...)
	for _, pc := range all {
		go c.readLoop(pc)
	}
	return c
}

func (c *hysteria2HopPacketConn) readLoop(pc net.PacketConn) {
	bufPtr := hopBufferPool.Get().(*[]byte)
	defer hopBufferPool.Put(bufPtr)
	buf := *bufPtr

	for {
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-c.done:
				return
			default:
				time.Sleep(10 * time.Millisecond)
				continue
			}
		}
		data := make([]byte, n)
		copy(data, buf[:n])
		select {
		case c.readCh <- hopPacket{payload: data, addr: addr, conn: pc}:
		case <-c.done:
			return
		}
	}
}

func (c *hysteria2HopPacketConn) ReadFrom(p []byte) (n int, addr net.Addr, err error) {
	pkt, err := hopReceive(&c.deadline, c.readCh, c.done)
	if err != nil {
		return 0, nil, err
	}
	c.routes.remember(pkt.addr.String(), pkt.conn)
	return copy(p, pkt.payload), pkt.addr, nil
}

func (c *hysteria2HopPacketConn) WriteTo(p []byte, addr net.Addr) (n int, err error) {
	if targetConn, found := c.routes.lookup(addr.String()); found && targetConn != nil {
		return targetConn.WriteTo(p, addr)
	}
	return c.mainConn.WriteTo(p, addr)
}

func (c *hysteria2HopPacketConn) Close() error {
	var firstErr error
	c.closeOnce.Do(func() {
		close(c.done)
		if err := c.mainConn.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		for _, pc := range c.extraConns {
			if err := pc.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	})
	return firstErr
}

func (c *hysteria2HopPacketConn) LocalAddr() net.Addr {
	return c.mainConn.LocalAddr()
}

func (c *hysteria2HopPacketConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	return c.SetWriteDeadline(t)
}

func (c *hysteria2HopPacketConn) SetReadDeadline(t time.Time) error {
	c.deadline.set(t)
	return nil
}

func (c *hysteria2HopPacketConn) SetWriteDeadline(t time.Time) error {
	_ = c.mainConn.SetWriteDeadline(t)
	for _, pc := range c.extraConns {
		_ = pc.SetWriteDeadline(t)
	}
	return nil
}
