package kernel

import (
	"context"
	"io"
	"net"
	"os"
	"runtime"
	"runtime/pprof"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// 浸泡测试：设 PANDORA_SOAK_SECONDS=秒数 才跑（缺省跳过，不进常规门禁）。
//
// 在一个 Trojan 入站上持续做短连接（限速用户与不限速用户混合）并反复增删用户，
// 每 10 秒采样一次堆、goroutine 与 fd；结束后停掉负载，断言 goroutine 与 fd 回到基线、
// 堆没有随时间单调上涨。要看真实长跑趋势，把秒数调到小时级，在受控机器上跑。
func TestSoakTrojanChurn(t *testing.T) {
	secs, _ := strconv.Atoi(os.Getenv("PANDORA_SOAK_SECONDS"))
	if secs <= 0 {
		t.Skip("设 PANDORA_SOAK_SECONDS 才跑浸泡测试")
	}
	upstream := startEchoUpstream(t)
	c := &NativeCore{}
	scope := core.TagScopePrefix("soak")
	fast := core.User{ID: 1, UUID: "soak-free"}
	slow := core.User{ID: 2, UUID: "soak-slow", SpeedLimit: 80000}
	port, adapter := startSharedTrojanAdapter(t, c, upstream, soakPlane{target: upstream.String()}, scope+"in", map[string]any{"speed_limit_kbps": float64(200000)}, fast)

	fds := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			return -1
		}
		return len(entries)
	}
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	baseG, baseFD := runtime.NumGoroutine(), fds()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var conns, failures atomic.Int64
	worker := func(secret string, countFail bool) {
		defer wg.Done()
		payload := make([]byte, 4096)
		for {
			select {
			case <-stop:
				return
			default:
			}
			cl, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", itoa(port)), 3*time.Second)
			if err != nil {
				if countFail {
					failures.Add(1)
				}
				continue
			}
			_ = cl.SetDeadline(time.Now().Add(10 * time.Second))
			header := []byte(trojanPasswordProof(secret) + "\r\n")
			header = append(header, 1, 1)
			header = append(header, upstream.IP.To4()...)
			header = append(header, byte(upstream.Port>>8), byte(upstream.Port), '\r', '\n')
			_, werr := cl.Write(append(header, payload...))
			if _, rerr := io.ReadFull(cl, make([]byte, len(payload))); werr != nil || rerr != nil {
				if countFail {
					failures.Add(1)
				}
			}
			_ = cl.Close()
			conns.Add(1)
		}
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go worker("soak-free", true)
	}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go worker("soak-slow", false)
	}
	// 限速用户：打到限速桶路径，并反复增删（桶随用户删除回收）。
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
			}
			_ = adapter.AddUsers([]core.User{slow})
			time.Sleep(50 * time.Millisecond)
			_ = adapter.DelUsers([]string{slow.UUID})
		}
	}()

	var samples []uint64
	deadline := time.After(time.Duration(secs) * time.Second)
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
loop:
	for {
		select {
		case <-tick.C:
			h := heap()
			samples = append(samples, h)
			t.Logf("t+%ds 堆 %.1f MiB goroutine %d fd %d 连接 %d 失败 %d", len(samples)*10, float64(h)/(1<<20), runtime.NumGoroutine(), fds(), conns.Load(), failures.Load())
		case <-deadline:
			break loop
		}
	}
	if p := os.Getenv("PANDORA_SOAK_HEAPPROF"); p != "" {
		runtime.GC()
		if f, err := os.Create(p); err == nil {
			_ = pprof.WriteHeapProfile(f)
			_ = f.Close()
		}
	}
	close(stop)
	wg.Wait()
	// 停掉负载后最多等 40 秒，让收尾与空闲回收走完，再比基线。
	// 标准库 splice 的管道池靠 GC 回收（sync.Pool + 终结器），空闲时不 GC 就不会还 fd，所以等待中主动 GC。
	for i := 0; i < 8; i++ {
		runtime.GC()
		runtime.GC()
		time.Sleep(500 * time.Millisecond)
		if runtime.NumGoroutine() <= baseG+20 && fds() <= baseFD+20 {
			break
		}
		time.Sleep(5 * time.Second)
		t.Logf("停负载后 %ds：goroutine %d fd %d", (i+1)*5, runtime.NumGoroutine(), fds())
	}

	if f := failures.Load(); f > conns.Load()/100 {
		t.Errorf("失败 %d / 连接 %d 超过 1%%", f, conns.Load())
	}
	if g := runtime.NumGoroutine(); g > baseG+20 {
		t.Errorf("goroutine 没回基线：%d -> %d", baseG, g)
	}
	if fd := fds(); fd >= 0 && fd > baseFD+20 {
		kinds := map[string]int{}
		if es, err := os.ReadDir("/proc/self/fd"); err == nil {
			for _, e := range es {
				l, _ := os.Readlink("/proc/self/fd/" + e.Name())
				if len(l) > 12 {
					l = l[:12]
				}
				kinds[l]++
			}
		}
		t.Logf("fd 类型分布：%v", kinds)
		t.Errorf("fd 没回基线：%d -> %d", baseFD, fd)
	}
	if n := len(samples); n >= 4 {
		// 后半段平均堆不超过前半段 1.5 倍加 8 MiB：粗判单调上涨。
		var a, b float64
		for i, s := range samples {
			if i < n/2 {
				a += float64(s)
			} else {
				b += float64(s)
			}
		}
		a /= float64(n / 2)
		b /= float64(n - n/2)
		if b > a*1.5+8*(1<<20) {
			t.Errorf("堆疑似持续上涨：前半 %.1f MiB，后半 %.1f MiB", a/(1<<20), b/(1<<20))
		}
	}
}

// soakPlane 直连回声上游、不记录任何东西（长跑里记录会让夹具自己涨堆）。
type soakPlane struct{ target string }

func (p soakPlane) DialTCP(ctx context.Context, _ route.Meta, _ M.Socksaddr) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", p.target)
}

func (p soakPlane) ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error) {
	return nil, io.ErrUnexpectedEOF
}
