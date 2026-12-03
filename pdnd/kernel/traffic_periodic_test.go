package kernel

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// TCP 流量按周期计入：一条持续 3 个上报周期的连接，每个周期的 GetTraffic 都拿到
// 这个周期里的增量，而不是等连接结束一次性入账（原先长连接跨多少周期都是 0，
// 进程被强杀就全丢）。
// trafficPeriodWait 是每个周期等计数到齐的上限。-race 与其他 job 并发时
// 1 秒偶发不够（10-09 红过一次、同提交重跑绿）；计数只会涨到正好等于、
// 不会超，放宽上限不放过错误。
const trafficPeriodWait = 5 * time.Second

func TestLongConnectionTrafficIsReportedEachPeriod(t *testing.T) {
	for _, p := range lifecycleProtos() {
		t.Run(p.name, func(t *testing.T) {
			echo := startLifecycleEcho(t, false)
			user := p.user(0)
			c, port, tag := startLifecycleCore(t, p, []core.User{user})
			conn, err := p.dial(port, user, echo.addr())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			// 握手本身的字节先清掉，后面每个周期只看这一周期发的那段。
			// 上下行都要等齐：上行在写给上游之后才累加，回显先到、下行先记上的时候，
			// 只等下行就会把预热的 6 字节上行留到第 1 个周期（上行 1006）。
			if err := echoOnce(conn, "warmup"); err != nil {
				t.Fatal(err)
			}
			var warm core.UserTraffic
			if ok, why := waitFor(trafficPeriodWait, func() (bool, string) {
				traffic, _ := c.GetTraffic(tag)
				for _, x := range traffic {
					warm.Upload += x.Upload
					warm.Download += x.Download
				}
				n := int64(len("warmup"))
				return warm.Upload == n && warm.Download == n, fmt.Sprintf("预热上行 %d 下行 %d", warm.Upload, warm.Download)
			}); !ok {
				t.Fatal(why)
			}
			for period := 1; period <= 3; period++ {
				payload := strings.Repeat(fmt.Sprint(period), 1000*period)
				if err := echoOnce(conn, payload); err != nil {
					t.Fatal(err)
				}
				// 下行计数在写给客户端之后才累加，客户端读到回显时计数可能还差最后
				// 一笔：在本周期内短暂轮询累加，总数必须正好等于这一周期的字节数。
				var got core.UserTraffic
				ok, why := waitFor(trafficPeriodWait, func() (bool, string) {
					traffic, err := c.GetTraffic(tag)
					if err != nil {
						return false, err.Error()
					}
					for _, x := range traffic {
						if x.ID == user.ID {
							got.Upload += x.Upload
							got.Download += x.Download
						}
					}
					return got.Upload == int64(len(payload)) && got.Download == int64(len(payload)),
						fmt.Sprintf("上行 %d 下行 %d", got.Upload, got.Download)
				})
				// 计的是协议解出来的应用层字节，与 payload 等长。
				if !ok {
					t.Fatalf("第 %d 个周期（连接仍开着）：%s，期望各 %d", period, why, len(payload))
				}
			}
		})
	}
}

// waitTraffic 累加 snap 的快照（每次快照取走即清零），按用户与链式成员合并，直到 done 为真或
// 3 秒到期，返回累计结果。上下行都是写出去之后才记账（core/relay.go 的 emit；UDP 在
// WritePacket / flush 之后），客户端收到回显时最后一笔可能还没记上：连接还开着时，不能
// 只取一次快照就断言。入站已经 Close 的不用它（Close 等所有连接收尾）。
func waitTraffic(t testing.TB, snap func() ([]core.UserTraffic, error), done func([]core.UserTraffic) bool) []core.UserTraffic {
	t.Helper()
	var sum []core.UserTraffic
	at := map[core.UserTraffic]int{}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		traffic, err := snap()
		if err != nil {
			t.Fatal(err)
		}
		for _, tr := range traffic {
			key := core.UserTraffic{ID: tr.ID, ChainCode: tr.ChainCode, ChainGroup: tr.ChainGroup}
			i, ok := at[key]
			if !ok {
				i, at[key] = len(sum), len(sum)
				sum = append(sum, key)
			}
			sum[i].Upload += tr.Upload
			sum[i].Download += tr.Download
		}
		if done(sum) || time.Now().After(deadline) {
			return sum
		}
	}
}

// bothWays 是 waitTraffic 最常用的条件：ids 里每个用户的上下行都记上了。
func bothWays(ids ...int64) func([]core.UserTraffic) bool {
	return func(sum []core.UserTraffic) bool {
		for _, id := range ids {
			var up, down int64
			for _, tr := range sum {
				if tr.ID == id {
					up, down = up+tr.Upload, down+tr.Download
				}
			}
			if up == 0 || down == 0 {
				return false
			}
		}
		return true
	}
}
