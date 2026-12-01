package kernel

import (
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 计数器在锁内取到、锁外累加，快照恰好落在两步中间：关掉之后还在收尾的会话（SS UDP
// 的上行在 hub 共用的读循环里，会话收尾不等它）就是这样，add 原先也是。原先 refs=0 的
// 计数器当场被删，随后的字节加在没人上报的计数器上。现在要连续两次快照都没人碰、refs=0
// 才删，这类间隙至少有一整个上报周期去做完 Add。
func TestUserCounterSurvivesSnapshotBetweenLookupAndAdd(t *testing.T) {
	user := core.User{ID: 8801, UUID: "idle-grace-fixture"}
	for _, tc := range []struct {
		name string
		// take 在锁内取到计数器、在锁外交给调用方，模拟各条路径取计数器的方式。
		take func(s *userSessions) *userCounter
	}{
		{"锁内取到、锁外累加", func(s *userSessions) *userCounter {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.counterLocked(user)
		}},
		{"会话已关、上行还在收尾", func(s *userSessions) *userCounter {
			sess := s.open(user, s.epoch())
			sess.close()
			return sess.counter
		}},
		{"上一轮已空闲的计数器再被取用", func(s *userSessions) *userCounter {
			s.add(user, 1, 1)
			s.snapshot() // 这一轮 refs=0、取走 1/1，计数器进入空闲
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.counterLocked(user)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s userSessions
			c := tc.take(&s)
			first := s.snapshot() // 落在取到计数器之后、累加之前
			c.up.Add(17)
			c.down.Add(23)
			up1, down1 := sumTraffic(first)
			up2, down2 := sumTraffic(s.snapshot())
			if up1+up2 != 17 || down1+down2 != 23 {
				t.Fatalf("间隙里的字节没记上：上行 %d 下行 %d，期望 17 / 23", up1+up2, down1+down2)
			}
			// 不能只增不减：没人再碰的计数器，再过一轮快照就删掉。
			s.snapshot()
			s.mu.Lock()
			left := len(s.traffic)
			s.mu.Unlock()
			if left != 0 {
				t.Fatalf("连续两轮没人用的计数器还留着 %d 个", left)
			}
		})
	}
}
