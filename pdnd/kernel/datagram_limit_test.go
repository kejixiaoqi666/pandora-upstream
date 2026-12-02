//go:build unix

package kernel

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/internal/udprecv"
)

// 第 5 轮复审（review-r4）L1–L3 的守卫。

// 卡在写回的冷态会话的常驻上限（L1）：上游连发大包（TUIC 单包可到 0xffff，hy2 上限
// 4096），写回卡住。冷态每次复制按已复制的容量封顶 128KB，超出的那几包留在批量组里
// 零拷贝写回（批量组占着名额，全局受名额约束），所以：
//   - 每个卡住会话复制出的缓冲 ≤ 128KB（hy2：32×4096 恰好 128KB，不会超出）；
//   - 另有至多「批量名额」个会话各占着一个 2MB 批量组。
//
// 改前复制完就还批量组，名额一还，下一个会话又能借来复制 32 个大包：每个卡住的
// 会话各占 32×64KB=2MB 复制缓冲，不受名额约束。
func TestHy2DownlinkStuckLargePacketsBounded(t *testing.T) {
	if raceEnabled {
		t.Skip("race 检测器自带的分配会抬高堆，不量")
	}
	const sessions = 128
	const perSessionBudget = 128<<10 + 32<<10 // 复制上限 128KB，另给会话本身的结构留 32KB
	for _, tc := range []struct {
		name  string
		size  int
		count int
	}{
		{"tuic-33000", 33000, 36}, {"tuic-60000", 60000, 36}, {"hy2-4096", 4096, 36},
		// 略大于 2 的幂的包长：实际块取整到下一个 2 的幂，预算要按块算（review-r5 K1）。
		{"tuic-4097x35", 4097, 35}, {"tuic-16385x11", 16385, 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := make([]byte, tc.size)
			hold := make(chan struct{})
			before := heapAfterGC() - downlinkStockBytes()
			srcs := make([]*fakeUpstream, sessions)
			conns := make([]*downlinkTestConn, sessions)
			var waits []func()
			for i := range srcs {
				srcs[i] = newFakeUpstream()
				burst := make([][]byte, tc.count)
				for k := range burst {
					burst[k] = payload
				}
				srcs[i].push(burst...)
				// 前两轮小组各 2 包照常写回，第三轮（批量组）写回第 5 包时卡住。
				conns[i] = &downlinkTestConn{memTestClientConn: newMemTestClientConn(), after: 4, hold: hold}
				waits = append(waits, runTestDownlinkWarm(conns[i], srcs[i], int64(63000+i), newHy2WarmLimit(1)))
			}
			waitDownlink(t, "全部卡在写回", func() bool {
				for _, conn := range conns {
					if conn.writes.Load() < 5 {
						return false
					}
				}
				return true
			})
			heldBatch := len(hy2DownlinkBatchSlots)
			after := heapAfterGC() - downlinkStockBytes()
			close(hold)
			for i, src := range srcs {
				src.close()
				waits[i]()
			}
			delta := int64(after) - int64(before) - int64(heldBatch)*hy2UDPBatch*hy2UDPMaxDatagram
			perSession := delta / sessions
			t.Logf("%s：%d 个会话卡在写回，扣掉占着名额的 %d 个批量组后每会话 %d 字节（上限 %d）", tc.name, sessions, heldBatch, perSession, perSessionBudget)
			if perSession > perSessionBudget {
				t.Fatalf("每个卡住的会话常驻 %d 字节，超过 %d：复制出的大包不受名额约束", perSession, perSessionBudget)
			}
			if len(hy2DownlinkBatchSlots) != 0 {
				t.Fatalf("批量名额没还：%d", len(hy2DownlinkBatchSlots))
			}
		})
	}
}

// 成串到达的中低速流量不进热态（L2，审查员的成串到达探针）：256 个会话每 33ms 来一串
// 12 包、串内相隔约 250µs（约每秒 360 包，视频帧、游戏快照常见）。进热态按整段判：
// 段龄满一段（100ms）时按「段内包数 ≥ 段龄 / 2ms」（每秒 500 包）才进，这类会话一串 12 包摊在
// 33ms 上不够。热态名额平均占用不超过 3（另有一个每毫秒一包的会话应在热态，占 1 个）。
// race 下会话数减半。
// 改回「段起点起收够门槛包数就进」（半段判），每一串都进一段热态，名额被占满。
func TestHy2DownlinkPacedBurstStaysCold(t *testing.T) {
	sessions := 256
	if raceEnabled {
		// race 下 256 个发包 goroutine 在小机器上会被拖慢，减半免得测的是调度。
		sessions = 128
	}
	limit := newHy2WarmLimit(64)
	var srcs []*fakeUpstream
	var waits []func()
	for i := range sessions {
		src := newFakeUpstream()
		srcs = append(srcs, src)
		waits = append(waits, runTestDownlinkWarm(&downlinkTestConn{memTestClientConn: newMemTestClientConn()}, src, int64(64000+i%8), limit))
	}
	stop := make(chan struct{})
	var feeders sync.WaitGroup
	var sentBursts atomic.Int64
	start := time.Now()
	for i, src := range srcs {
		feeders.Add(1)
		go func() {
			defer feeders.Done()
			// 按绝对时刻排串：机器忙、某一串晚了 5ms 以上就跳过，不补发，免得两串挤在
			// 一起（那就真成了高速流量），测的是串的节奏而不是调度延迟。
			next := start.Add(time.Duration(i%33) * time.Millisecond)
			for {
				select {
				case <-stop:
					return
				case <-time.After(time.Until(next)):
				}
				if time.Since(next) <= 5*time.Millisecond {
					for k := range 12 {
						if k > 0 {
							time.Sleep(250 * time.Microsecond)
						}
						src.push(make([]byte, 60))
					}
					sentBursts.Add(1)
				}
				next = next.Add(33 * time.Millisecond)
				for time.Until(next) < 0 {
					next = next.Add(33 * time.Millisecond)
				}
			}
		}()
	}
	fast := newFakeUpstream()
	fastConn := &downlinkTestConn{memTestClientConn: newMemTestClientConn()}
	fastWait := runTestDownlinkWarm(fastConn, fast, 64999, limit)
	feeders.Add(1)
	go func() {
		defer feeders.Done()
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				fast.push(make([]byte, 60))
			}
		}
	}()
	time.Sleep(300 * time.Millisecond)
	const samples = 100
	occupied, peak, fastWarm := 0, 0, 0
	for range samples {
		time.Sleep(10 * time.Millisecond)
		n := limit.inUse()
		occupied += n
		peak = max(peak, n)
		fast.mu.Lock()
		if !fast.deadline.IsZero() {
			fastWarm++
		}
		fast.mu.Unlock()
	}
	close(stop)
	feeders.Wait()
	elapsed := time.Since(start)
	for i, src := range srcs {
		src.close()
		waits[i]()
	}
	fast.close()
	fastWait()
	planned := int64(sessions) * int64(elapsed/(33*time.Millisecond))
	if sent := sentBursts.Load(); sent*5 < planned*4 {
		t.Fatalf("只发出 %d 串，计划约 %d 串（不到 80%%）：机器太慢，用例成了空跑", sent, planned)
	}
	average := float64(occupied) / samples
	t.Logf("成串到达 %d 会话：热态名额平均占用 %.2f、最高 %d（名额 %d）；每毫秒一包的会话 %d/%d 次采样在热态", sessions, average, peak, cap(limit.slots), fastWarm, samples)
	if average > 3 {
		t.Fatalf("成串到达的中低速会话平均占着 %.2f 个热态名额：进入没按整段判", average)
	}
	if fastWarm < samples*7/10 {
		t.Fatalf("每毫秒一包的会话只有 %d/%d 次采样在热态", fastWarm, samples)
	}
}

// 生产入口用全进程共享的热态名额（L3）：经 hy2DownlinkUDP 真入口跑一个每毫秒一包的
// 会话，进热态期间 hy2DownlinkWarm.inUse() > 0。生产调用处改成每会话一份名额，这里
// 永远看不到共享名额被占，变红。
func TestHy2DownlinkUDPUsesSharedWarmLimit(t *testing.T) {
	if !udprecv.Supported {
		t.Skip("本平台没有就绪收包")
	}
	upstream, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Close()
	sender, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer sender.Close()
	u := newHy2UDPUpstream(upstream)
	conn := newMemTestClientConn()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	share := hy2DownlinkBatchShares.join(65000)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer hy2DownlinkBatchShares.leave(65000)
		var down atomic.Int64
		hy2DownlinkUDP(ctx, conn, u, share, nil, &down)
	}()
	if used := hy2DownlinkWarm.inUse(); used != 0 {
		t.Fatalf("开始前共享热态名额已被占 %d 个（别的用例没收尾）", used)
	}
	stop := make(chan struct{})
	var feeder sync.WaitGroup
	feeder.Add(1)
	go func() {
		defer feeder.Done()
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_, _ = sender.WriteTo(make([]byte, 100), upstream.LocalAddr())
			}
		}
	}()
	seen := false
	deadline := time.Now().Add(3 * time.Second)
	for !seen && time.Now().Before(deadline) {
		seen = hy2DownlinkWarm.inUse() > 0
		time.Sleep(time.Millisecond)
	}
	close(stop)
	feeder.Wait()
	cancel()
	_ = upstream.SetDeadline(time.Now())
	<-done
	if !seen {
		t.Fatal("每毫秒一包的会话经生产入口跑了 3 秒，共享热态名额一次都没被占：生产路径没用 hy2DownlinkWarm")
	}
	if used := hy2DownlinkWarm.inUse(); used != 0 {
		t.Fatalf("会话结束后共享热态名额还占着 %d 个", used)
	}
}

// trim 的语义：只回收 before 之前就没再被借过的存货，之后还回的保留，次序不变。
func TestHy2StockTrimKeepsRecent(t *testing.T) {
	type item struct{ id int }
	s := &hy2Stock[item]{alloc: func() *item { return &item{} }}
	for i := range 5 {
		s.items = append(s.items, hy2Stocked[item]{item: &item{id: i}, used: int64(10 * (i + 1))})
	}
	s.trim(30) // used 10、20 早于 30，回收；30、40、50 保留
	if got := s.size(); got != 3 {
		t.Fatalf("回收后剩 %d 件，期望 3", got)
	}
	for i, want := range []int{2, 3, 4} {
		if s.items[i].item.id != want {
			t.Fatalf("第 %d 件是 %d，期望 %d", i, s.items[i].item.id, want)
		}
	}
	s.trim(0)
	if s.size() != 3 {
		t.Fatal("before 早于全部存货时不该回收")
	}
	s.trim(100)
	if s.size() != 0 {
		t.Fatalf("before 晚于全部存货时应全部回收，剩 %d", s.size())
	}
	if got := s.get(); got == nil || s.allocs.Load() != 1 {
		t.Fatal("存货空时 get 应新分配一件")
	}
}

// 各存货表按自己的回收时长回收：闲置 10 秒的下行小组（5 秒）被回收，上行凑批缓冲
// （30 秒）保留。上行改成和下行一样 5 秒，这里变红（上行周期性重新分配，见
// hy2UplinkStockIdle 的探针数据）。
func TestHy2StockJanitorPerStockIdle(t *testing.T) {
	now := hy2StockNow()
	probe := &udprecv.Batch{}
	uplink := &hy2UplinkBatch{}
	hy2DownlinkProbeStock.mu.Lock()
	hy2DownlinkProbeStock.items = append([]hy2Stocked[udprecv.Batch]{{item: probe, used: now - int64(10*time.Second)}}, hy2DownlinkProbeStock.items...)
	hy2DownlinkProbeStock.mu.Unlock()
	hy2UplinkBatchStock.mu.Lock()
	hy2UplinkBatchStock.items = append([]hy2Stocked[hy2UplinkBatch]{{item: uplink, used: now - int64(10*time.Second)}}, hy2UplinkBatchStock.items...)
	hy2UplinkBatchStock.mu.Unlock()
	hy2StockJanitor.run(now)
	contains := func(items int, at func(int) bool) bool {
		for i := range items {
			if at(i) {
				return true
			}
		}
		return false
	}
	hy2DownlinkProbeStock.mu.Lock()
	probeKept := contains(len(hy2DownlinkProbeStock.items), func(i int) bool { return hy2DownlinkProbeStock.items[i].item == probe })
	hy2DownlinkProbeStock.mu.Unlock()
	hy2UplinkBatchStock.mu.Lock()
	uplinkKept := contains(len(hy2UplinkBatchStock.items), func(i int) bool { return hy2UplinkBatchStock.items[i].item == uplink })
	hy2UplinkBatchStock.mu.Unlock()
	hy2UplinkBatchStock.trim(now) // 收尾：去掉测试放进去的那件
	if probeKept {
		t.Fatal("闲置 10 秒的下行小组没被回收（下行 5 秒）")
	}
	if !uplinkKept {
		t.Fatal("闲置 10 秒的上行凑批缓冲被回收了（上行 30 秒）")
	}
}

// 超出复制上限、从批量组零拷贝写回的大包也不串会话（review-r5 K2）：16 个冷态会话
// （热态名额为 0），每包 33000B、按会话 id 填字节，写回时让出调度；批量组要等这几包
// 写完才还。改成复制完就还批量组，别的会话会借走同一组覆盖掉，坏包上万。
func TestHy2DownlinkLargeOverflowIsolation(t *testing.T) {
	const sessions = 16
	const size = 33000
	const rounds = 30
	const per = 40
	srcs := make([]*fakeUpstream, sessions)
	conns := make([]*downlinkTestConn, sessions)
	var waits []func()
	payloads := make([][]byte, sessions)
	for i := range srcs {
		id := byte(i + 1)
		payloads[i] = make([]byte, size)
		for j := range payloads[i] {
			payloads[i][j] = id
		}
		srcs[i] = newFakeUpstream()
		conns[i] = &downlinkTestConn{memTestClientConn: newMemTestClientConn(), check: func(b []byte) bool {
			time.Sleep(20 * time.Microsecond)
			for _, x := range b {
				if x != id {
					return false
				}
			}
			return len(b) == size
		}}
		waits = append(waits, runTestDownlinkWarm(conns[i], srcs[i], int64(75000+i), newHy2WarmLimit(0)))
	}
	for range rounds {
		for i, src := range srcs {
			burst := make([][]byte, per)
			for k := range burst {
				burst[k] = payloads[i]
			}
			src.push(burst...)
		}
		time.Sleep(time.Millisecond)
	}
	waitDownlink(t, "全部写回", func() bool {
		var n int64
		for _, c := range conns {
			n += c.writes.Load()
		}
		return n == sessions*rounds*per
	})
	for i, src := range srcs {
		src.close()
		waits[i]()
	}
	var bad int64
	for _, c := range conns {
		bad += c.bad.Load()
	}
	if bad != 0 {
		t.Fatalf("%d / %d 包写回的内容不属于本会话", bad, sessions*rounds*per)
	}
}

// 音视频混合流不进热态（review-r5 K3）：每 20ms 一个音频包，加每 33ms 一串 12 包
// （约每秒 414 包）或每 40ms 一串 10 包（约每秒 300 包），都低于每秒 500 包。进热态要
// 一段 100ms 的平均速率到每秒 500 包，窗口里凑不出来；只按 20ms 窗口判时，开段的音频
// 包紧挨着一串就能凑够，名额平均被占约 62/64。热态名额平均占用不超过 3。
func TestHy2DownlinkMixedAVStaysCold(t *testing.T) {
	for _, shape := range []struct {
		burst  int
		period time.Duration
	}{{12, 33 * time.Millisecond}, {10, 40 * time.Millisecond}} {
		t.Run(fmt.Sprintf("audio+%dper%v", shape.burst, shape.period), func(t *testing.T) {
			sessions := 256
			if raceEnabled {
				sessions = 128
			}
			limit := newHy2WarmLimit(64)
			var srcs []*fakeUpstream
			var waits []func()
			for i := range sessions {
				src := newFakeUpstream()
				srcs = append(srcs, src)
				waits = append(waits, runTestDownlinkWarm(&downlinkTestConn{memTestClientConn: newMemTestClientConn()}, src, int64(74000+i%8), limit))
			}
			stop := make(chan struct{})
			var feeders sync.WaitGroup
			var sentBursts atomic.Int64
			start := time.Now()
			// paced 按绝对时刻每 period 调一次 emit，晚到 5ms 以上就跳过、不补发。
			paced := func(offset, period time.Duration, emit func()) {
				defer feeders.Done()
				next := start.Add(offset)
				for {
					select {
					case <-stop:
						return
					case <-time.After(time.Until(next)):
					}
					if time.Since(next) <= 5*time.Millisecond {
						emit()
					}
					next = next.Add(period)
					for time.Until(next) < 0 {
						next = next.Add(period)
					}
				}
			}
			for i, src := range srcs {
				feeders.Add(2)
				go paced(time.Duration(i%20)*time.Millisecond, 20*time.Millisecond, func() { src.push(make([]byte, 60)) })
				go paced(time.Duration(i%33)*time.Millisecond, shape.period, func() {
					for k := range shape.burst {
						if k > 0 {
							time.Sleep(250 * time.Microsecond)
						}
						src.push(make([]byte, 60))
					}
					sentBursts.Add(1)
				})
			}
			time.Sleep(300 * time.Millisecond)
			const samples = 100
			occupied, peak := 0, 0
			for range samples {
				time.Sleep(10 * time.Millisecond)
				n := limit.inUse()
				occupied += n
				peak = max(peak, n)
			}
			close(stop)
			feeders.Wait()
			elapsed := time.Since(start)
			for i, src := range srcs {
				src.close()
				waits[i]()
			}
			planned := int64(sessions) * int64(elapsed/shape.period)
			if sent := sentBursts.Load(); sent*5 < planned*4 {
				t.Fatalf("只发出 %d 串，计划约 %d 串（不到 80%%）：机器太慢，用例成了空跑", sent, planned)
			}
			average := float64(occupied) / samples
			t.Logf("音频 + 每 %v 一串 %d 包，%d 会话：热态名额平均占用 %.2f、最高 %d（名额 %d）", shape.period, shape.burst, sessions, average, peak, cap(limit.slots))
			if average > 3 {
				t.Fatalf("音视频混合流平均占着 %.2f 个热态名额：进热态的窗口太短", average)
			}
		})
	}
}

// holdingSource 的 Ready 借到组后就卡住，模拟「刚借到组就被调度挂起」的冷态会话。
type holdingSource struct {
	*fakeUpstream
	release chan struct{}
	held    *atomic.Int64
}

func (s holdingSource) Ready(_ int, borrow func() *udprecv.Batch, giveBack func(*udprecv.Batch)) (*udprecv.Batch, int, error) {
	b := borrow()
	s.held.Add(1)
	<-s.release
	s.held.Add(-1)
	giveBack(b)
	return nil, 0, errFakeUpstreamClosed
}

// 冷态名额（hy2DownlinkColdSlots）：两倍名额的冷态会话都借到组就被挂起时，同时
// 借出的小组不超过名额，其余会话等名额、不占组；全部还完名额归零。去掉名额（冷态
// 直接从存货借），这里同时借出两倍名额，VPC 上对应小组存货涨到 250–720 组。
func TestHy2DownlinkColdSlotsBoundProbeGroups(t *testing.T) {
	limit := cap(hy2DownlinkColdSlots)
	sessions := 2 * limit
	release := make(chan struct{})
	var held atomic.Int64
	var wg sync.WaitGroup
	for i := range sessions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			userID := int64(77000 + i)
			share := hy2DownlinkBatchShares.join(userID)
			defer hy2DownlinkBatchShares.leave(userID)
			var down atomic.Int64
			src := holdingSource{fakeUpstream: newFakeUpstream(), release: release, held: &held}
			d := &hy2Downlink{ctx: context.Background(), conn: &downlinkTestConn{memTestClientConn: newMemTestClientConn()}, src: src, size: hy2UDPBatch, share: share, down: &down, warmLimit: newHy2WarmLimit(0)}
			d.run()
		}()
	}
	waitDownlink(t, "名额借满", func() bool { return held.Load() >= int64(limit) })
	time.Sleep(50 * time.Millisecond)
	peak := held.Load()
	close(release)
	wg.Wait()
	t.Logf("%d 个冷态会话借到组即挂起：同时借出 %d 组（名额 %d）", sessions, peak, limit)
	if peak > int64(limit) {
		t.Fatalf("同时借出 %d 组，超过冷态名额 %d", peak, limit)
	}
	if n := len(hy2DownlinkColdSlots); n != 0 {
		t.Fatalf("会话都结束后冷态名额还占着 %d 个", n)
	}
}

// 小组收到的包总能整包复制（review-r6 J1 前提的运行期一面）：单包上限的块乘小组包数
// 不超过复制预算。编译期断言钉住常量，这里钉住 hy2CopyBlockSize 的算法。
func TestHy2ProbeGroupAlwaysFullyCopied(t *testing.T) {
	if got := hy2DownlinkProbeBatch * hy2CopyBlockSize(hy2UDPMaxDatagram); got > hy2DownlinkCopyBudget {
		t.Fatalf("小组 %d 包、每包块 %d，合计 %d 超过复制预算 %d", hy2DownlinkProbeBatch, hy2CopyBlockSize(hy2UDPMaxDatagram), got, hy2DownlinkCopyBudget)
	}
}

// 冷态名额不被卡在写回的会话拖死（review-r6 J1）：名额数 + 8 个冷态会话各收 2 个
// 40000B 的包后卡在写回（QUIC 发送队列满、对端不回 ACK），名额应全部空着，另一个会话
// 照常在 1 秒内收到并写回。小组走零拷贝写回（预算改小等）时，卡住的会话持着名额，
// 别的冷态会话全部收不到包。
func TestHy2DownlinkColdSlotsSurviveStuckWriteback(t *testing.T) {
	stuck := cap(hy2DownlinkColdSlots) + 8
	hold := make(chan struct{})
	var srcs []*fakeUpstream
	var conns []*downlinkTestConn
	var waits []func()
	big := make([]byte, 40000)
	for i := range stuck {
		src := newFakeUpstream()
		conn := &downlinkTestConn{memTestClientConn: newMemTestClientConn(), hold: hold}
		srcs = append(srcs, src)
		conns = append(conns, conn)
		waits = append(waits, runTestDownlinkWarm(conn, src, int64(78000+i), newHy2WarmLimit(0)))
		src.push(big, big)
	}
	// 等它们都卡到写回上（2 秒）；名额被占满时多出来的会话连包都收不到，照样往下量。
	reached := 0
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		reached = 0
		for _, c := range conns {
			if c.writes.Load() > 0 {
				reached++
			}
		}
		if reached == stuck {
			break
		}
	}
	held := len(hy2DownlinkColdSlots)
	free := newFakeUpstream()
	freeConn := &downlinkTestConn{memTestClientConn: newMemTestClientConn()}
	freeWait := runTestDownlinkWarm(freeConn, free, 78999, newHy2WarmLimit(0))
	free.push(make([]byte, 100))
	deadline := time.Now().Add(time.Second)
	for freeConn.writes.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	written := freeConn.writes.Load()
	close(hold)
	for i, src := range srcs {
		src.close()
		waits[i]()
	}
	free.close()
	freeWait()
	t.Logf("%d 个冷态会话里 %d 个卡在写回：冷态名额占用 %d/%d，另一会话 1 秒内写回 %d 包", stuck, reached, held, cap(hy2DownlinkColdSlots), written)
	if held != 0 {
		t.Fatalf("卡在写回的冷态会话占着 %d 个冷态名额", held)
	}
	if written == 0 {
		t.Fatal("别的冷态会话 1 秒内没能写回：冷态名额被卡在写回的会话占满")
	}
	if reached != stuck {
		t.Fatalf("只有 %d/%d 个会话收到包：其余在等冷态名额", reached, stuck)
	}
}
