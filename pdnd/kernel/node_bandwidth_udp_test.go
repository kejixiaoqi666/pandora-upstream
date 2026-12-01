package kernel

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ss2022ref "github.com/sagernet/sing-shadowsocks/shadowaead_2022"

	"github.com/aegispanel/nodeagent/core"
)

// 总带宽与 SS UDP：经真实 ApplyInbound 起的经典 AEAD 与 SS2022 入站。
//
// 8 Mbps = 1e6 B/s，桶容量与 UDP 欠账额度都是 50 ms 的量（50000 字节）。

const bandwidthTestRate = 1_000_000 // 8 Mbps，字节/秒

type bandwidthSSVariant struct {
	name string
	raw  map[string]any
	dial func(port int, user core.User, target *net.TCPAddr) (net.Conn, error)
	udp  func(t *testing.T, port int, user core.User) net.PacketConn
}

func bandwidthSSVariants() []bandwidthSSVariant {
	return []bandwidthSSVariant{
		{
			name: "aes-128-gcm",
			raw:  map[string]any{"method": "aes-128-gcm"},
			dial: dialLifecycleSS,
			udp: func(t *testing.T, port int, user core.User) net.PacketConn {
				pc, _ := ssUDPTestClient(t, port, user.UUID)
				return pc
			},
		},
		{
			name: "2022-blake3-aes-128-gcm",
			raw:  map[string]any{"method": "2022-blake3-aes-128-gcm", "password": base64.StdEncoding.EncodeToString(ss2022TestIPSK(16))},
			dial: func(port int, user core.User, target *net.TCPAddr) (net.Conn, error) {
				return dialDeviceWiringSS2022(port, user.UUID, target)
			},
			udp: func(t *testing.T, port int, user core.User) net.PacketConn {
				t.Helper()
				raw, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = raw.Close() })
				method, err := ss2022ref.New("2022-blake3-aes-128-gcm", [][]byte{ss2022TestIPSK(16), ss2022UserPSK(user.UUID, 16)}, nil)
				if err != nil {
					t.Fatal(err)
				}
				return method.DialPacketConn(raw)
			},
		},
	}
}

// startBandwidthSS 起一个配了 8 Mbps 总带宽的 SS 入站，返回端口。
func startBandwidthSS(t *testing.T, v bandwidthSSVariant, users ...core.User) int {
	t.Helper()
	raw := map[string]any{"bandwidth_limit_mbps": json.Number("8")}
	for k, val := range v.raw {
		raw[k] = val
	}
	SetShutdownDrain(0) // 收尾时不等 UDP 会话自然结束
	t.Cleanup(func() { SetShutdownDrain(DefaultShutdownDrain) })
	_, port, _ := startLifecycleCore(t, lifecycleProto{name: "shadowsocks", raw: raw}, users)
	return port
}

// startBandwidthTCPLoad 开 n 条经 SS 到回显上游的连接一直写满、一直读，返回累计读回的字节数。
func startBandwidthTCPLoad(t *testing.T, v bandwidthSSVariant, port int, user core.User, n int) *atomic.Int64 {
	t.Helper()
	echo := startLifecycleEcho(t, false)
	var got atomic.Int64
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait) // 最后才跑：下面各连接的 Close 先跑完，读写协程才会退出
	for range n {
		conn, err := v.dial(port, user, echo.addr())
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(2)
		go func() {
			defer wg.Done()
			buf := make([]byte, 32<<10)
			for {
				if _, err := conn.Write(buf); err != nil {
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			buf := make([]byte, 32<<10)
			for {
				k, err := conn.Read(buf)
				got.Add(int64(k))
				if err != nil {
					return
				}
			}
		}()
		t.Cleanup(func() { _ = conn.Close() })
	}
	return &got
}

// 验收：一个用户用 16 条 TCP 把 8 Mbps 压满时，另一个用户的 SS UDP（每 20 ms 一个探测包）照样送达、往返不被拖慢，
// TCP 的合计吞吐仍不超过上限加突发。改前（UDP 在共用读循环里等令牌）往返 p50 18 秒、最长 36 秒。
func TestNodeBandwidthSSUDPUnderTCPLoad(t *testing.T) {
	if testing.Short() {
		t.Skip("限速测试需要真实等待")
	}
	for _, v := range bandwidthSSVariants() {
		t.Run(v.name, func(t *testing.T) {
			heavy := core.User{ID: 7101, UUID: "bandwidth-heavy"}
			probe := core.User{ID: 7102, UUID: "bandwidth-probe"}
			port := startBandwidthSS(t, v, heavy, probe)
			load := startBandwidthTCPLoad(t, v, port, heavy, 16)
			time.Sleep(time.Second) // 先把桶压满

			target := hy2EchoUDP(t)
			pc := v.udp(t, port, probe)
			const probes = 150
			sent := make([]time.Time, probes)
			var mu sync.Mutex
			var rtts []time.Duration
			readerDone := make(chan struct{})
			go func() {
				defer close(readerDone)
				buf := make([]byte, 2048)
				for {
					_ = pc.SetReadDeadline(time.Now().Add(time.Second))
					n, _, err := pc.ReadFrom(buf)
					if err != nil {
						return
					}
					if n != 8 {
						continue
					}
					seq := binary.BigEndian.Uint64(buf[:8])
					mu.Lock()
					if seq < probes {
						rtts = append(rtts, time.Since(sent[seq]))
					}
					mu.Unlock()
				}
			}()
			before, start := load.Load(), time.Now()
			for i := range probes {
				mu.Lock()
				sent[i] = time.Now()
				mu.Unlock()
				if _, err := pc.WriteTo(binary.BigEndian.AppendUint64(nil, uint64(i)), target); err != nil {
					t.Fatal(err)
				}
				time.Sleep(20 * time.Millisecond)
			}
			tcp, elapsed := load.Load()-before, time.Since(start)
			<-readerDone

			mu.Lock()
			defer mu.Unlock()
			slices.Sort(rtts)
			if len(rtts) == 0 {
				t.Fatal("UDP 探测一个都没回来")
			}
			p50, p90 := rtts[len(rtts)/2], rtts[len(rtts)*9/10]
			// TCP 回显的上下行都过桶：读回 x 字节即合计 2x。
			mbps := float64(2*tcp) * 8 / elapsed.Seconds() / 1e6
			t.Logf("UDP 探测 %d/%d 回来，往返 p50=%v p90=%v 最长=%v；同期 TCP 上下行合计 %.2f Mbps", len(rtts), probes, p50, p90, rtts[len(rtts)-1], mbps)
			if len(rtts) < probes*8/10 {
				t.Errorf("UDP 送达 %d/%d，低于 80%%", len(rtts), probes)
			}
			if p90 > 200*time.Millisecond {
				t.Errorf("UDP 往返 p90=%v，超过 200ms", p90)
			}
			// 上限加突发（桶容量 + UDP 欠账额度）再给 15% 的测量余量（窗口两端在途的数据）。
			if limit := (bandwidthTestRate*elapsed.Seconds() + 100_000) * 1.15; float64(2*tcp) > limit {
				t.Errorf("TCP 合计 %.2f Mbps，超过上限", mbps)
			}
			if float64(2*tcp) < bandwidthTestRate*elapsed.Seconds()/2 {
				t.Errorf("TCP 合计只有 %.2f Mbps，负载没压满，用例不成立", mbps)
			}
		})
	}
}

// TCP 与 UDP 共用同一个桶，UDP 会话经 ApplyInbound 装的数据面同样计入：TCP 压满的同时 UDP 灌包，
// 两者合计仍不超过上限加突发（UDP 不受限或另起一个桶时合计远超上限），TCP 也不被 UDP 饿死。
func TestNodeBandwidthSharedByTCPAndUDP(t *testing.T) {
	if testing.Short() {
		t.Skip("限速测试需要真实等待")
	}
	v := bandwidthSSVariants()[0]
	user := core.User{ID: 7103, UUID: "bandwidth-mixed"}
	port := startBandwidthSS(t, v, user)
	load := startBandwidthTCPLoad(t, v, port, user, 4)
	// 回显服务自己数收到的字节：上行被放行的量只在这里看得到（上行吃光份额时回包会被丢）。
	echo, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	var up, down atomic.Int64
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := echo.ReadFrom(buf)
			if err != nil {
				return
			}
			up.Add(int64(n))
			_, _ = echo.WriteTo(buf[:n], addr)
		}
	}()
	pc := v.udp(t, port, user)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		buf := make([]byte, 2048)
		for {
			_ = pc.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, _, err := pc.ReadFrom(buf)
			down.Add(int64(n))
			if err != nil {
				select {
				case <-stop:
					return
				default:
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		payload := make([]byte, 1200)
		for { // 约 9.6 Mbps：单 UDP 就超过上限
			select {
			case <-stop:
				return
			default:
			}
			_, _ = pc.WriteTo(payload, echo.LocalAddr())
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(500 * time.Millisecond) // 先压满
	tcp0, up0, down0, start := load.Load(), up.Load(), down.Load(), time.Now()
	time.Sleep(2 * time.Second)
	tcp, udpUp, udpDown, elapsed := load.Load()-tcp0, up.Load()-up0, down.Load()-down0, time.Since(start)
	close(stop)
	wg.Wait()

	// 都过桶：TCP 回显读回 x 即上下行合计 2x；UDP 上行看回显服务收到的，下行看客户端收到的。
	mbps := func(n float64) float64 { return n * 8 / elapsed.Seconds() / 1e6 }
	total := float64(2*tcp + udpUp + udpDown)
	t.Logf("2 秒内 TCP 合计 %.2f Mbps，UDP 上行 %.2f、下行 %.2f Mbps，总计 %.2f Mbps", mbps(float64(2*tcp)), mbps(float64(udpUp)), mbps(float64(udpDown)), mbps(total))
	if limit := (bandwidthTestRate*elapsed.Seconds() + 100_000) * 1.15; total > limit {
		t.Fatalf("TCP 与 UDP 合计 %.2f Mbps，超过 8 Mbps 上限", mbps(total))
	}
	if udpUp == 0 {
		t.Fatal("UDP 一个包都没放行")
	}
	// 有 TCP 在等时 UDP 最多拿一半：TCP 至少应有上限的四分之一（留出测量余量）。
	if float64(2*tcp) < bandwidthTestRate*elapsed.Seconds()/4 {
		t.Fatalf("TCP 被 UDP 灌包饿死：只有 %.2f Mbps", mbps(float64(2*tcp)))
	}
}

// 被总带宽丢掉的 UDP 上行包不计流量：经真实 ApplyInbound 起的 SS 入站，约 4.8 Mbps 灌 1 秒，记下的上行
// 等于上游实际收到的；不配上限的对照同样相等。改前丢包时 WriteTo 返回 len(p)，1 Mbps 下记了约 4 倍。
func TestNodeBandwidthDroppedUDPNotBilled(t *testing.T) {
	if testing.Short() {
		t.Skip("限速测试需要真实等待")
	}
	for _, limited := range []bool{false, true} {
		t.Run(fmt.Sprintf("limited=%v", limited), func(t *testing.T) {
			raw := map[string]any{"method": "aes-128-gcm"}
			if limited {
				raw["bandwidth_limit_mbps"] = json.Number("1")
			}
			SetShutdownDrain(0)
			t.Cleanup(func() { SetShutdownDrain(DefaultShutdownDrain) })
			user := core.User{ID: 7104, UUID: "bandwidth-billing"}
			c, port, tag := startLifecycleCore(t, lifecycleProto{name: "shadowsocks", raw: raw}, []core.User{user})
			sink, err := net.ListenPacket("udp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sink.Close() })
			var received atomic.Int64
			go func() {
				buf := make([]byte, 2048)
				for {
					n, _, err := sink.ReadFrom(buf)
					if err != nil {
						return
					}
					received.Add(int64(n))
				}
			}()
			pc, _ := ssUDPTestClient(t, port, user.UUID)
			payload := make([]byte, 1200)
			for end := time.Now().Add(time.Second); time.Now().Before(end); {
				_, _ = pc.WriteTo(payload, sink.LocalAddr())
				time.Sleep(2 * time.Millisecond)
			}
			time.Sleep(300 * time.Millisecond)
			traffic, err := c.GetTraffic(tag)
			if err != nil {
				t.Fatal(err)
			}
			var billed int64
			for _, tr := range traffic {
				if tr.ID == user.ID {
					billed += tr.Upload
				}
			}
			got := received.Load()
			t.Logf("上游收到 %d 字节，记上行 %d 字节", got, billed)
			if got == 0 || billed < got-2400 || billed > got+2400 {
				t.Fatalf("记上行 %d 字节，上游实际收到 %d 字节", billed, got)
			}
		})
	}
}
