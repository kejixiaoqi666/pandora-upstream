package kernel

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

// Juicity 的 UDP 与 AnyTLS 的 UoT 也套用户限速（与 hy2 / TUIC 同一口径，见 hysteria2_bbr_test.go
// 的 TestHysteria2UDPUsesUserSpeedLimit）：1000 kbps 的用户灌 400 包×1000 字节，一秒窗口里
// 回来的不超过「桶容量 + 一秒令牌」折成的包数；不限速时几百毫秒全回来。这两条走可靠的流，
// 上行等令牌即是对客户端的背压，不丢包，所以收完整后还要再等一阵才全部回来。
const (
	udpLimitKbps    = 1000
	udpLimitPackets = 400
	udpLimitSize    = 1000
)

// udpLimitMaxInWindow 是一秒窗口里按限速最多能回来的包数（放 10% 余量）。
func udpLimitMaxInWindow() int {
	return (core.SpeedLimitBurst(udpLimitKbps) + core.SpeedLimitBytesPerSecond(udpLimitKbps)) / udpLimitSize * 11 / 10
}

func TestJuicityUDPUsesUserSpeedLimit(t *testing.T) {
	_, client := startJuicityLoopbackUser(t, core.User{ID: 9301, UUID: "2b7d4e1f-9a3c-4d5e-8f6a-1b2c3d4e5f60", SpeedLimit: udpLimitKbps})
	udp := openJuicityUDPStream(t, client)
	defer udp.Close()
	var got atomic.Int64
	go func() {
		for {
			if _, _, err := readJuicityPacket(udp); err != nil {
				return
			}
			got.Add(1)
		}
	}()
	target := juicityAddress{typ: 1, Host: "127.0.0.1", Port: 53}
	payload := make([]byte, udpLimitSize)
	start := time.Now()
	go func() {
		// 上行等令牌会把流写满、阻塞在这里，所以另起 goroutine 发。每毫秒一包（与 hy2 的
		// 用例同节奏）：一口气灌会把回声侧的 UDP socket 灌溢出，不限速也收不满，用例就空了。
		for i := 0; i < udpLimitPackets; i++ {
			if _, err := udp.Write(marshalJuicityPacket(target, payload)); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(time.Second - time.Since(start))
	n := int(got.Load())
	if max := udpLimitMaxInWindow(); n > max {
		t.Fatalf("1 秒内回来 %d 包，按 %d kbps 至多约 %d：限速没套到 Juicity UDP", n, udpLimitKbps, max)
	}
	if n < 20 {
		t.Fatalf("1 秒内只回来 %d 包，链路没通", n)
	}
}

func TestUOTUsesUserSpeedLimit(t *testing.T) {
	user := core.User{ID: 9302, UUID: "uot-limited", SpeedLimit: udpLimitKbps}
	var limiters core.SpeedLimiters
	c := newUOTRoutedPacketConn(context.Background(), &hysteriaEchoPlane{}, route.Meta{Network: "udp", Protocol: "anytls"}, uotUDPLimits{
		userID: user.ID, limiter: limiters.For(user),
	})
	t.Cleanup(func() { _ = c.Close() })
	var got atomic.Int64
	go func() {
		buf := make([]byte, 64<<10)
		for {
			if _, _, err := c.ReadFrom(buf); err != nil {
				return
			}
			got.Add(1)
		}
	}()
	payload := make([]byte, udpLimitSize)
	start := time.Now()
	go func() {
		for i := 0; i < udpLimitPackets; i++ {
			if _, err := c.WriteTo(payload, uotTarget(53)); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(time.Second - time.Since(start))
	n := int(got.Load())
	if max := udpLimitMaxInWindow(); n > max {
		t.Fatalf("1 秒内回来 %d 包，按 %d kbps 至多约 %d：限速没套到 UoT", n, udpLimitKbps, max)
	}
	if n < 20 {
		t.Fatalf("1 秒内只回来 %d 包，链路没通", n)
	}
}
