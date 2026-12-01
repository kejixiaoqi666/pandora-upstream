package kernel

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 真 add 与快照并发：快照随时取走增量、删掉 refs=0 的计数器，所有字节最后都要收回来，一字节不丢。
// 原先 add 解锁之后才累加，夹在中间的快照把计数器删了，那一笔就加在没人上报的计数器上。
func TestUserSessionsAddConcurrentWithSnapshot(t *testing.T) {
	var s userSessions
	user := core.User{ID: 8802, UUID: "add-concurrent-fixture"}
	const writers, perWriter = 8, 12500
	var got, done sync.WaitGroup
	var up, down int64
	stop := make(chan struct{})
	got.Add(1)
	go func() {
		defer got.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			u, d := sumTraffic(s.snapshot())
			up, down = up+u, down+d
		}
	}()
	for range writers {
		done.Add(1)
		go func() {
			defer done.Done()
			for range perWriter {
				s.add(user, 1, 1)
			}
		}()
	}
	done.Wait()
	close(stop)
	got.Wait()
	u, d := sumTraffic(s.snapshot())
	if up+u != writers*perWriter || down+d != writers*perWriter {
		t.Fatalf("收回上行 %d 下行 %d，期望各 %d", up+u, down+d, writers*perWriter)
	}
	s.snapshot() // refs 为 0 的计数器空闲一轮才删
	if n := trafficCounters(&s); n != 0 {
		t.Fatalf("没人用的计数器还留着 %d 个", n)
	}
}

// trafficCounters 是流量表里还有几个计数器。转发结束、refs 归还之后，再空闲一轮快照
// （refs 为 0 的计数器要连续两次快照没人碰才删）就该删干净：漏掉 release 的路径会一直留着。
func trafficCounters(s *userSessions) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.traffic)
}

// BenchmarkUserSessionsAdd 是 UDP 逐包、XUDP 记一笔流量的开销，同一适配器上多个用户并发记。
func BenchmarkUserSessionsAdd(b *testing.B) {
	var s userSessions
	var next atomic.Int64
	b.RunParallel(func(pb *testing.PB) {
		user := core.User{ID: 8900 + next.Add(1), UUID: "bench"}
		for pb.Next() {
			s.add(user, 1200, 0)
		}
	})
}
