//go:build linux

package core

import (
	"bytes"
	"crypto/rand"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

// 两端一开始就是裸 TCP：两个方向都走 splice，字节与计数不差。
func TestRelaySpliceBothRawTCP(t *testing.T) {
	before := relaySpliceSwitches.Load()
	var up, down atomic.Int64
	client, upstream, done := relayFixture(t, RelayOptions{Up: &up, Down: &down})
	payload := make([]byte, 3<<20+777)
	_, _ = rand.Read(payload)
	go func() { _, _ = client.Write(payload); _ = client.(*net.TCPConn).CloseWrite() }()
	got, err := io.ReadAll(upstream)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("上游收到 %d 字节 err=%v，与发出的不一致", len(got), err)
	}
	back := payload[:1<<20+13]
	go func() { _, _ = upstream.Write(back); _ = upstream.(*net.TCPConn).CloseWrite() }()
	gotBack, err := io.ReadAll(client)
	if err != nil || !bytes.Equal(gotBack, back) {
		t.Fatalf("客户端收到 %d 字节 err=%v，与发出的不一致", len(gotBack), err)
	}
	select {
	case n := <-done:
		if n[0] != int64(len(payload)) || n[1] != int64(len(back)) || up.Load() != n[0] || down.Load() != n[1] {
			t.Fatalf("返回 %v 计数 up=%d down=%d", n, up.Load(), down.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Relay 没有返回")
	}
	if got := relaySpliceSwitches.Load() - before; got < 2 {
		t.Fatalf("两个方向都该走 splice，实际切换 %d 次", got)
	}
}

// switchingConn 模拟 Vision 直通：前 head 字节经「外层」（这里用按位取反代替加解密）
// 读写，之后两侧各自变成裸 TCP 透传并经 DirectRead / DirectWrite 交出底层连接。
type switchingConn struct {
	*net.TCPConn
	head int

	readMu  sync.Mutex
	readN   int
	writeMu sync.Mutex
	writeN  int
}

func invert(b []byte) {
	for i := range b {
		b[i] = ^b[i]
	}
}

func (c *switchingConn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if c.readN >= c.head {
		return c.TCPConn.Read(p)
	}
	if rest := c.head - c.readN; len(p) > rest {
		p = p[:rest] // 不多读：直通之后的字节必须留在 socket 里给 splice
	}
	n, err := c.TCPConn.Read(p)
	invert(p[:n])
	c.readN += n
	return n, err
}

func (c *switchingConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.writeN >= c.head {
		return c.TCPConn.Write(p)
	}
	rest := c.head - c.writeN
	if len(p) <= rest {
		buf := append([]byte(nil), p...)
		invert(buf)
		n, err := c.TCPConn.Write(buf)
		c.writeN += n
		return n, err
	}
	buf := append([]byte(nil), p[:rest]...)
	invert(buf)
	n, err := c.TCPConn.Write(buf)
	c.writeN += n
	if err != nil {
		return n, err
	}
	m, err := c.TCPConn.Write(p[rest:])
	return n + m, err
}

func (c *switchingConn) DirectRead() net.Conn {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if c.readN >= c.head {
		return c.TCPConn
	}
	return nil
}

func (c *switchingConn) DirectWrite() net.Conn {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.writeN >= c.head {
		return c.TCPConn
	}
	return nil
}

// 客户端一侧中途变成裸 TCP：上行从 copyAdaptive、下行从 copyRaw 都要能切到 splice，
// 切换前后的字节一个不差、一个不重。
func TestRelaySwitchesToSpliceMidStream(t *testing.T) {
	for _, limited := range []bool{false, true} {
		name := "unlimited"
		var limiter *rate.Limiter
		if limited {
			name = "limited"
			limiter = rate.NewLimiter(rate.Limit(400<<20), 64<<10)
		}
		t.Run(name, func(t *testing.T) {
			before := relaySpliceSwitches.Load()
			client, clientSide := tcpPair(t)
			upstreamSide, upstream := tcpPair(t)
			const head = 5000
			sw := &switchingConn{TCPConn: clientSide.(*net.TCPConn), head: head}
			var up, down atomic.Int64
			done := make(chan [2]int64, 1)
			go func() {
				u, d := Relay(sw, upstreamSide, RelayOptions{Up: &up, Down: &down, Limiter: limiter})
				done <- [2]int64{u, d}
			}()

			payload := make([]byte, 2<<20+321)
			_, _ = rand.Read(payload)
			// 客户端：前 head 字节按「外层」编码发，之后裸发。
			wire := append([]byte(nil), payload...)
			invert(wire[:head])
			go func() {
				_, _ = client.Write(wire)
				_ = client.(*net.TCPConn).CloseWrite()
			}()
			got, err := io.ReadAll(upstream)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("上行：上游收到 %d 字节 err=%v，与发出的不一致", len(got), err)
			}

			back := payload[:1<<20+99]
			go func() {
				_, _ = upstream.Write(back)
				_ = upstream.(*net.TCPConn).CloseWrite()
			}()
			gotBack, err := io.ReadAll(client)
			if err != nil {
				t.Fatal(err)
			}
			// 客户端看到的线上字节：前 head 字节是「外层」编码过的。
			wantBack := append([]byte(nil), back...)
			invert(wantBack[:head])
			if !bytes.Equal(gotBack, wantBack) {
				t.Fatalf("下行：客户端收到 %d 字节，与发出的不一致", len(gotBack))
			}
			select {
			case n := <-done:
				if n[0] != int64(len(payload)) || n[1] != int64(len(back)) {
					t.Fatalf("返回 %v", n)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Relay 没有返回")
			}
			if got := relaySpliceSwitches.Load() - before; got < 2 {
				t.Fatalf("两个方向都该切到 splice，实际切换 %d 次", got)
			}
		})
	}
}

// 源是 TLS 这类有状态的连接时不碰 splice（两端不都是裸 TCP）。
func TestRelaySpliceEndsRejectsNonTCP(t *testing.T) {
	a, b := tcpPair(t)
	r := newRelayState(nil, nil, RelayOptions{})
	if d, s := r.spliceEnds(b, &SplitStream{R: a, W: a, C: a}); d != nil || s != nil {
		t.Fatal("SplitStream 不是裸 TCP，不该走 splice")
	}
	if d, s := r.spliceEnds(b, a); d == nil || s == nil {
		t.Fatal("两端都是 *net.TCPConn，该走 splice")
	}
}
