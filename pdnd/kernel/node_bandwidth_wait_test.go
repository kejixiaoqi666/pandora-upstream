package kernel

import (
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// TCP 按到达顺序取额度：桶欠着账时 8 条连接依次（间隔 5 ms）各写一块，取到的顺序就是到达顺序。
// 改前所有在等的连接按同一个时长睡、一起醒，谁先抢到锁谁先扣，每一轮都是抽签，排在前面的可能一直轮不到
// （审查实测 8 Mbps、64 条连接时单次写最长等 6.7 秒，x/time/rate 是 0.8 秒）。
func TestNodeBandwidthWaitsInArrivalOrder(t *testing.T) {
	b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("1")}})
	b.mu.Lock()
	b.tokens = -float64(b.step) // 每块 4 KiB，前后两块之间要等约 33 ms
	b.mu.Unlock()
	const conns = 8
	order := make(chan int, conns)
	for i := range conns {
		raw, peer := net.Pipe()
		t.Cleanup(func() { _ = raw.Close(); _ = peer.Close() })
		go func() { _, _ = io.Copy(io.Discard, peer) }()
		c := limitTCP(raw, b)
		go func() {
			if _, err := c.Write(make([]byte, b.step)); err == nil {
				order <- i
			}
		}()
		time.Sleep(5 * time.Millisecond)
	}
	var got []int
	for range conns {
		select {
		case i := <-order:
			got = append(got, i)
		case <-time.After(3 * time.Second):
			t.Fatalf("3 秒内只写完 %v", got)
		}
	}
	if want := []int{0, 1, 2, 3, 4, 5, 6, 7}; !slices.Equal(got, want) {
		t.Fatalf("取到额度的顺序是 %v，期望按到达顺序 %v", got, want)
	}
}

// 有人在排队时新来的不插队：队首还在等、余额刚回到 0（不再欠账）的那一刻，新来的也排到队尾；只有队列空时
// 余额 ≥ 0 才直接取（enqueue 的快路径）。插队的话队首被一直挤到后面，按到达顺序就不成立了。
func TestNodeBandwidthNoCutInWhenBalanceZero(t *testing.T) {
	b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("1")}})
	freeze := func(tokens float64) { // 定住余额：last 设到将来，enqueue / poll 里的回填不加额度
		b.mu.Lock()
		b.tokens, b.last = tokens, time.Now().Add(time.Hour)
		b.mu.Unlock()
	}
	freeze(-1)
	head := b.enqueue(100)
	if head == nil {
		t.Fatal("前提不成立：欠着账时应排队")
	}
	freeze(0)
	late := b.enqueue(100)
	if late == nil {
		t.Fatal("队首还在等，余额为 0 时新来的直接取走了额度（插队）")
	}
	if ok, _ := b.poll(late); ok {
		t.Fatal("后来的在队首之前取到了额度")
	}
	if ok, _ := b.poll(head); !ok {
		t.Fatal("余额为 0 时队首应取到")
	}
	b.leave(late)
}

// 每条连接反复「读、被截止时间打断、再读」：交出的总量照样不超过 rate·T + 容量 + 一个 step。
// held 留到下次交出时同样要先取额度；不取的话每次重读都白拿一块（审查实测 512 条连接交出 18 Gbps，上界约 8 Mbps）。
func TestNodeBandwidthRepeatedCanceledReadsStayInBudget(t *testing.T) {
	b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("1")}})
	const conns, duration = 32, 500 * time.Millisecond
	var delivered atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for i := range conns {
		raw, peer := net.Pipe()
		t.Cleanup(func() { _ = raw.Close(); _ = peer.Close() })
		go func() {
			buf := make([]byte, 32<<10)
			for {
				if _, err := peer.Write(buf); err != nil {
					return
				}
			}
		}()
		c := limitTCP(raw, b)
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(i), 1))
			buf := make([]byte, 32<<10)
			for time.Since(start) < duration {
				_ = c.SetReadDeadline(time.Now().Add(time.Duration(r.IntN(3000)) * time.Microsecond))
				n, _ := c.Read(buf)
				delivered.Add(int64(n))
			}
		}()
	}
	wg.Wait()
	limit := b.burst + float64(b.step) + b.rate*time.Since(start).Seconds()
	t.Logf("%d 条连接反复被打断，交出 %d 字节，上界 %.0f", conns, delivered.Load(), limit)
	if float64(delivered.Load()) > limit {
		t.Fatalf("交出 %d 字节，超过额度上界 %.0f", delivered.Load(), limit)
	}
}

// heldConn 建一条留着 6 字节（"abcdef"）的连接：桶欠着 1 秒，底层读到之后等额度被截止时间打断。
func heldConn(t *testing.T) (net.Conn, *nodeBandwidth) {
	t.Helper()
	b := drainedBandwidth()
	raw, peer := net.Pipe()
	t.Cleanup(func() { _ = raw.Close(); _ = peer.Close() })
	go func() { _, _ = peer.Write([]byte("abcdef")) }()
	c := limitTCP(raw, b)
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if n, err := c.Read(make([]byte, 6)); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("前提不成立：n=%d err=%v", n, err)
	}
	return c, b
}

// 连接关了、入站关了、截止时间已过时不再交出留着的数据，即使桶里有额度（改前先取额度、取到就交，不看这几样；
// 入站关闭原来只在等过一轮之后才查，余额够时走不到）。入站关了以后的写同样不写出去。
func TestNodeBandwidthHeldNotDeliveredAfterStop(t *testing.T) {
	refill := func(b *nodeBandwidth) {
		b.mu.Lock()
		b.tokens = b.burst
		b.mu.Unlock()
	}
	t.Run("关连接", func(t *testing.T) {
		c, b := heldConn(t)
		refill(b)
		_ = c.Close()
		if n, err := c.Read(make([]byte, 6)); n != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("关闭后 Read 得到 n=%d err=%v，期望 0 与 ErrClosed", n, err)
		}
	})
	t.Run("关入站", func(t *testing.T) {
		c, b := heldConn(t)
		refill(b)
		_ = c.SetReadDeadline(time.Time{}) // 只留入站关闭这一个理由
		b.close()
		if n, err := c.Read(make([]byte, 6)); n != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("入站关闭后 Read 得到 n=%d err=%v，期望 0 与 ErrClosed", n, err)
		}
	})
	t.Run("关入站后写", func(t *testing.T) {
		b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("100")}})
		raw, peer := net.Pipe()
		t.Cleanup(func() { _ = raw.Close(); _ = peer.Close() })
		got := make(chan int, 1)
		go func() {
			n, _ := peer.Read(make([]byte, 6))
			got <- n
		}()
		c := limitTCP(raw, b)
		b.close()
		n, err := c.Write([]byte("abcdef"))
		_ = raw.Close()
		if m := <-got; n != 0 || m != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("入站关闭后 Write 得到 n=%d err=%v、对端收到 %d 字节，期望全是 0 与 ErrClosed", n, err, m)
		}
	})
	t.Run("截止时间已过", func(t *testing.T) {
		c, b := heldConn(t)
		refill(b)
		_ = c.SetReadDeadline(time.Now().Add(-time.Second))
		if n, err := c.Read(make([]byte, 6)); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("截止时间已过 Read 得到 n=%d err=%v，期望 0 与超时", n, err)
		}
		_ = c.SetReadDeadline(time.Time{})
		buf := make([]byte, 6)
		if n, err := c.Read(buf); err != nil || string(buf[:n]) != "abcdef" {
			t.Fatalf("撤掉截止时间后应交出留着的数据：%q err=%v", buf[:n], err)
		}
	})
}

// net.Conn 允许并发 Read：16 个协程同时各读 1 字节，留着的 6 字节每个恰好交出一次（-race 下跑）。
func TestNodeBandwidthHeldConcurrentReads(t *testing.T) {
	c, b := heldConn(t)
	b.mu.Lock()
	b.tokens = b.burst
	b.mu.Unlock()
	_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	var mu sync.Mutex
	var got []byte
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 1)
			if n, _ := c.Read(buf); n > 0 {
				mu.Lock()
				got = append(got, buf[:n]...)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	slices.Sort(got)
	if string(got) != "abcdef" {
		t.Fatalf("并发读交出 %q，期望 abcdef 各一次", got)
	}
}

// 被打断的读写要出队：留在队里的票不会再来取，排在它后面的永远轮不到。分别打断队首与队中间的一个，
// 后面的照常写完（桶欠一块，每块约 33 ms）。
func TestNodeBandwidthInterruptedLeavesQueue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		victim int // 第几个被截止时间打断
	}{{"队首", 0}, {"队中间", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			b := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("1")}})
			b.mu.Lock()
			b.tokens = -float64(b.step)
			b.mu.Unlock()
			const conns = 3
			results := make(chan error, conns)
			for i := range conns {
				raw, peer := net.Pipe()
				t.Cleanup(func() { _ = raw.Close(); _ = peer.Close() })
				go func() { _, _ = io.Copy(io.Discard, peer) }()
				c := limitTCP(raw, b)
				if i == tc.victim {
					_ = c.SetWriteDeadline(time.Now().Add(10 * time.Millisecond))
				}
				go func() {
					_, err := c.Write(make([]byte, b.step))
					results <- err
				}()
				time.Sleep(2 * time.Millisecond)
			}
			timeouts := 0
			for range conns {
				select {
				case err := <-results:
					if errors.Is(err, os.ErrDeadlineExceeded) {
						timeouts++
					} else if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("被打断的票留在队里，后面的写不完")
				}
			}
			if timeouts != 1 {
				t.Fatalf("超时 %d 次，期望只有被打断的那一个", timeouts)
			}
		})
	}
}
