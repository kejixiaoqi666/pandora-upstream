package streamframe

import (
	"net"
	"sync"
	"time"
)

const (
	// coalesceBacklog 是单个关联最多缓存的待发字节；写满时 Write 阻塞，把压力顶回上游。
	coalesceBacklog = 256 << 10
	// coalesceCloseWait 是关闭时等待积压发完的上限。
	coalesceCloseWait = time.Second
)

// Coalesce 把对 conn 的多次小写合成大写，用于 UoT 这类「一次一个数据报」的写法。
// 承载是按消息收发的 DataChannel 时，吞吐上限是消息条数而不是字节数：底层写不忙就原样一条一发，
// 不加延迟；底层写忙时后到的数据报自然攒成一条，一次发出。字节流本身不记录数据报边界，对端无感。
func Coalesce(conn net.Conn) net.Conn {
	c := &coalescedConn{Conn: conn, done: make(chan struct{})}
	c.notEmpty = sync.NewCond(&c.mu)
	c.notFull = sync.NewCond(&c.mu)
	go c.flushLoop()
	return c
}

type coalescedConn struct {
	net.Conn
	mu       sync.Mutex
	notEmpty *sync.Cond
	notFull  *sync.Cond
	buf      []byte
	closed   bool
	err      error
	done     chan struct{}
}

func (c *coalescedConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.buf) >= coalesceBacklog && !c.closed && c.err == nil {
		c.notFull.Wait()
	}
	if c.err != nil {
		return 0, c.err
	}
	if c.closed {
		return 0, net.ErrClosed
	}
	c.buf = append(c.buf, p...)
	c.notEmpty.Signal()
	return len(p), nil
}

func (c *coalescedConn) flushLoop() {
	defer close(c.done)
	var spare []byte
	for {
		c.mu.Lock()
		for len(c.buf) == 0 && !c.closed && c.err == nil {
			c.notEmpty.Wait()
		}
		if len(c.buf) == 0 || c.err != nil {
			c.mu.Unlock()
			return
		}
		chunk := c.buf
		c.buf = spare[:0]
		c.notFull.Broadcast()
		c.mu.Unlock()

		_, err := c.Conn.Write(chunk)
		spare = chunk
		if err != nil {
			c.mu.Lock()
			c.err = err
			c.notFull.Broadcast()
			c.mu.Unlock()
			return
		}
	}
}

func (c *coalescedConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.notEmpty.Broadcast()
	c.notFull.Broadcast()
	c.mu.Unlock()
	timer := time.NewTimer(coalesceCloseWait)
	defer timer.Stop()
	select {
	case <-c.done:
	case <-timer.C:
	}
	return c.Conn.Close()
}
