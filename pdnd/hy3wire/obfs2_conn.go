package hy3wire

import (
	"crypto/rand"
	"net"
	"sync"
	"time"
)

// Obfs2Conn 是逐包的 obfs2 包装：客户端用，服务端在没有批量接口时也用它。
// 解不开的包（校验不过、重放）直接丢掉接着读，不交给上层。
type Obfs2Conn struct {
	net.PacketConn
	obfs    *Obfs2
	replay  *ReplayGuard
	buffers sync.Pool
}

// NewObfs2Conn 包一层 obfs2。replay 非空时对握手包查重放（服务端用；客户端传 nil）。
func NewObfs2Conn(conn net.PacketConn, obfs *Obfs2, replay *ReplayGuard) *Obfs2Conn {
	c := &Obfs2Conn{PacketConn: conn, obfs: obfs, replay: replay}
	c.buffers.New = func() any {
		b := make([]byte, 0, 2048)
		return &b
	}
	return c
}

func (c *Obfs2Conn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.PacketConn.ReadFrom(p)
		if err != nil {
			return n, addr, err
		}
		size, ts, nonce, ok := c.obfs.Open(p[:n])
		if !ok {
			continue
		}
		if c.replay != nil && IsLongHeader(p[:size]) && !c.replay.Accept(nonce, ts, time.Now()) {
			continue
		}
		return size, addr, nil
	}
}

func (c *Obfs2Conn) WriteTo(p []byte, addr net.Addr) (int, error) {
	pooled := c.buffers.Get().(*[]byte)
	defer c.buffers.Put(pooled)
	need := len(p) + Obfs2Overhead + Obfs2MaxPad
	if cap(*pooled) < need {
		*pooled = make([]byte, need)
	}
	out := (*pooled)[:need]
	var rnd [Obfs2NonceSize + 1]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return 0, err
	}
	n := c.obfs.Seal(out, rnd[:Obfs2NonceSize], p, PadFor(len(p), rnd[Obfs2NonceSize]), time.Now())
	if _, err := c.PacketConn.WriteTo(out[:n], addr); err != nil {
		return 0, err
	}
	return len(p), nil
}
