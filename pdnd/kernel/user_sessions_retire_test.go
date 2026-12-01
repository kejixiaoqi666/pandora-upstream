package kernel

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 会话关了以后迟到的上行（SS / SS2022 UDP 的读循环与慢路径 worker）：计数器已被快照
// 退役、从表里删掉，这一笔要挪回表里，不丢、不重记。
func TestUserCounterLateUplinkAfterRetire(t *testing.T) {
	user := core.User{ID: 8801, UUID: "late-uplink-fixture"}
	t.Run("退役后迟到", func(t *testing.T) {
		var s userSessions
		sess := s.open(user, s.epoch())
		sess.close()
		up1, _ := sumTraffic(s.snapshot()) // 退役
		up2, _ := sumTraffic(s.snapshot())
		sess.addUp(17)
		up3, _ := sumTraffic(s.snapshot())
		if got := up1 + up2 + up3; got != 17 {
			t.Fatalf("迟到的上行没记上：%d，期望 17", got)
		}
		if n := trafficCounters(&s); n != 0 {
			t.Fatalf("挪回来的计数器上报后还留着 %d 个", n)
		}
	})
	t.Run("退役后同一个用户又连上", func(t *testing.T) {
		var s userSessions
		old := s.open(user, s.epoch())
		old.close()
		s.snapshot()
		s.snapshot()
		cur := s.open(user, s.epoch())
		cur.up().Add(23)
		old.addUp(17) // 旧会话的迟到上行，要并进表里新的计数器
		up, _ := sumTraffic(s.snapshot())
		cur.close()
		up2, _ := sumTraffic(s.snapshot())
		if up+up2 != 17+23 {
			t.Fatalf("上行 %d，期望旧 17 + 新 23", up+up2)
		}
	})
}

// 迟到的上行与退役交错：快照连着取（比生产频繁得多），总数守恒，结束后表里不留计数器。
func TestUserCounterLateUplinkConcurrentWithRetire(t *testing.T) {
	var s userSessions
	const workers, rounds, late = 8, 300, 5
	var total, reported atomic.Int64
	stop := make(chan struct{})
	var snapWG sync.WaitGroup
	snapWG.Add(1)
	go func() {
		defer snapWG.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			up, _ := sumTraffic(s.snapshot())
			reported.Add(up)
		}
	}()
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			user := core.User{ID: int64(9100 + w%3)} // 几个 worker 共用一个用户，退役后的计数器会被挪进别人正在用的那个
			for i := range rounds {
				sess := s.open(user, s.epoch())
				n := int64(i%7 + 1)
				sess.up().Add(n)
				sess.close()
				for range late {
					sess.addUp(n)
				}
				total.Add(n * (late + 1))
			}
		}()
	}
	wg.Wait()
	close(stop)
	snapWG.Wait()
	up, _ := sumTraffic(s.snapshot())
	if got := reported.Load() + up; got != total.Load() {
		t.Fatalf("上报上行 %d，实际累加 %d", got, total.Load())
	}
	if n := trafficCounters(&s); n != 0 {
		t.Fatalf("全部结束后计数器还留着 %d 个", n)
	}
}
