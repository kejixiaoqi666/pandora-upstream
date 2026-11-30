package streamframe

import (
	"errors"
	"io"
	"net"
	"sync"
)

const MaxDatagram = 4096

// BoundedPacket 收齐一个 UoT 数据报后再拷贝，调用方短缓冲不会破坏下一包边界。
func BoundedPacket(conn net.PacketConn) net.PacketConn { return &packetConn{PacketConn: conn} }

type packetConn struct {
	net.PacketConn
	readMu sync.Mutex
	buffer [65535]byte
}

func (c *packetConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if len(p) > MaxDatagram {
		return 0, errors.New("数据报超过 4096 字节")
	}
	n, err := c.PacketConn.WriteTo(p, addr)
	if err == nil {
		n = len(p)
	}
	return n, err
}

func (c *packetConn) ReadFrom(p []byte) (int, net.Addr, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	n, addr, err := c.PacketConn.ReadFrom(c.buffer[:])
	if err != nil {
		return 0, addr, err
	}
	if n > MaxDatagram || n > len(p) {
		return 0, addr, io.ErrShortBuffer
	}
	copy(p, c.buffer[:n])
	return n, addr, nil
}
