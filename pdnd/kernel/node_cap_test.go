package kernel

// 节点级限速 speed_limit_kbps 经真 Trojan 入站真的限住连接：配置取 gRPC 下发后的 json.Number 形态，
// 用户自己不限速（0）或远高于节点上限（100000）时，桶都按节点上限 128 kbps（16000 字节/秒）。
// 不等满 1 秒：令牌桶初始满桶 SpeedLimitBurst（64KiB），上下行共用；往返 P 字节共扣 2P，
// 超出满桶的部分只能按 16000 字节/秒补，所以耗时至少 (2P-满桶)/16000 秒。P 取得只比满桶的一半
// 多一点，限住时也只要两百毫秒；不限速或只限一个方向时几毫秒就完。用户与口令全是虚构的。

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestNodeCapEnforcedEndToEnd(t *testing.T) {
	const capKbps = 128
	users := []core.User{
		{ID: 7630, UUID: "qo-node-cap-unlimited", SpeedLimit: 0},
		{ID: 7631, UUID: "qo-node-cap-above", SpeedLimit: 100000},
	}
	echo := startLifecycleEcho(t, false)
	p := lifecycleProto{name: "trojan", raw: map[string]any{"speed_limit_kbps": json.Number(fmt.Sprint(capKbps))}}
	c, port, tag := startLifecycleCore(t, p, users)
	a, ok := deviceWiringAdapter(t, c, tag).(*trojanAdapter)
	if !ok {
		t.Fatalf("adapter=%T", deviceWiringAdapter(t, c, tag))
	}
	rate := core.SpeedLimitBytesPerSecond(capKbps)
	burst := core.SpeedLimitBurst(capKbps)
	payload := burst/2 + rate/10 // 往返共扣 2P，超出满桶 rate/5 字节，限住时至少 0.2 秒
	minElapsed := time.Duration(float64(2*payload-burst) / float64(rate) * float64(time.Second))
	for _, user := range users {
		t.Run(fmt.Sprintf("user_kbps_%d", user.SpeedLimit), func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			// 先取桶：连接认人时取到的是同一个（按用户与生效速度存），桶从此刻起是满的。
			l := a.limiters.For(user)
			if l == nil || int(l.Limit()) != rate {
				t.Fatalf("用户限速 %d 时桶=%v，期望按节点上限 %d 字节/秒", user.SpeedLimit, l, rate)
			}
			conn, err := dialLifecycleTrojan(port, user, echo.addr())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			qoEchoBulk(t, conn, payload)
			if got := time.Since(start); got < minElapsed {
				t.Fatalf("往返 %d 字节用了 %v，按节点上限至少要 %v：没限住", payload, got, minElapsed)
			}
		})
	}
}

// qoEchoBulk 写 n 字节并读回同样的 n 字节（边写边读，免得两头缓冲塞满）。
func qoEchoBulk(t *testing.T, conn net.Conn, n int) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	want := strings.Repeat("q", n)
	werr := make(chan error, 1)
	go func() {
		_, err := io.WriteString(conn, want)
		werr <- err
	}()
	got := make([]byte, n)
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatalf("读回显：%v", err)
	}
	if err := <-werr; err != nil {
		t.Fatalf("写：%v", err)
	}
	if string(got) != want {
		t.Fatal("回显内容不对")
	}
}
