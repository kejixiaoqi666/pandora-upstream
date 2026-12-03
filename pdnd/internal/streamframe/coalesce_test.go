package streamframe

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"
)

// gateConn 的 Write 受闸门控制，用来模拟「底层写忙」。
type gateConn struct {
	net.Conn
	gate   chan struct{}
	mu     sync.Mutex
	writes [][]byte
}

func (g *gateConn) Write(p []byte) (int, error) {
	<-g.gate
	g.mu.Lock()
	g.writes = append(g.writes, append([]byte(nil), p...))
	g.mu.Unlock()
	return len(p), nil
}

func (g *gateConn) snapshot() [][]byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([][]byte(nil), g.writes...)
}

func TestCoalesceIdleWritePassesThroughImmediately(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	g := &gateConn{Conn: left, gate: make(chan struct{}, 8)}
	c := Coalesce(g)
	defer c.Close()
	g.gate <- struct{}{}
	if _, err := c.Write([]byte("one")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for len(g.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	got := g.snapshot()
	if len(got) != 1 || string(got[0]) != "one" {
		t.Fatalf("空闲时应一条一发，实际 %q", got)
	}
}

func TestCoalesceMergesWritesWhileUnderlyingBusy(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	g := &gateConn{Conn: left, gate: make(chan struct{}, 8)}
	c := Coalesce(g)
	defer c.Close()
	// 第一条被取走后卡在闸门上，后面 10 条只能积压。
	if _, err := c.Write([]byte("a0")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	want := []byte("a0")
	for i := 1; i <= 10; i++ {
		p := []byte{'a', byte('0' + i%10)}
		want = append(want, p...)
		if _, err := c.Write(p); err != nil {
			t.Fatal(err)
		}
	}
	g.gate <- struct{}{}
	g.gate <- struct{}{}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && len(g.snapshot()) < 2 {
		time.Sleep(time.Millisecond)
	}
	got := g.snapshot()
	if len(got) != 2 {
		t.Fatalf("积压应合成一条，底层写 %d 次", len(got))
	}
	if all := bytes.Join(got, nil); !bytes.Equal(all, want) {
		t.Fatalf("字节顺序被破坏：%q 期望 %q", all, want)
	}
}

func TestCoalesceCloseFlushesBacklog(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	g := &gateConn{Conn: left, gate: make(chan struct{}, 8)}
	c := Coalesce(g)
	g.gate <- struct{}{}
	g.gate <- struct{}{}
	_, _ = c.Write([]byte("x"))
	_, _ = c.Write([]byte("y"))
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if all := bytes.Join(g.snapshot(), nil); string(all) != "xy" {
		t.Fatalf("关闭前应发完积压，实际 %q", all)
	}
	if _, err := c.Write([]byte("z")); err == nil {
		t.Fatal("关闭后写应报错")
	}
}
