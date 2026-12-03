//go:build linux

package udpbatch

import (
	"bytes"
	"net"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func pktOf(buf *[]byte, n int, addr *net.UDPAddr) outPkt { return outPkt{buf: buf, n: n, addr: addr} }

func TestBuildGroupsOnlyEqualSizedSameDestination(t *testing.T) {
	a := &net.UDPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 1000}
	a2 := &net.UDPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 1000} // 值相同、指针不同
	b := &net.UDPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 1000}
	buf := make([]byte, batchPktSize)
	p := &buf
	cases := []struct {
		name  string
		sizes []int
		addrs []*net.UDPAddr
		want  []int // 每条消息包含的报文数
	}{
		{"等长合成一条", []int{1200, 1200, 1200}, []*net.UDPAddr{a, a2, a}, []int{3}},
		{"更短的只能当最后一段", []int{1200, 1200, 800, 1200}, []*net.UDPAddr{a, a, a, a}, []int{3, 1}},
		{"更长的另起一条", []int{800, 1200, 1200}, []*net.UDPAddr{a, a, a}, []int{1, 2}},
		{"目的不同断开", []int{1200, 1200, 1200}, []*net.UDPAddr{a, b, b}, []int{1, 2}},
		{"空报文不合并", []int{0, 1200, 1200}, []*net.UDPAddr{a, a, a}, []int{1, 2}},
	}
	st := newSendState()
	for _, c := range cases {
		batch := make([]outPkt, len(c.sizes))
		for i := range batch {
			batch[i] = pktOf(p, c.sizes[i], c.addrs[i])
		}
		st.build(batch, true)
		if len(st.counts) != len(c.want) {
			t.Fatalf("%s：消息数 %v，应为 %v", c.name, st.counts, c.want)
		}
		for i, n := range c.want {
			if st.counts[i] != n {
				t.Fatalf("%s：分组 %v，应为 %v", c.name, st.counts, c.want)
			}
			if (n > 1) != (len(st.msgs[i].OOB) > 0) {
				t.Fatalf("%s：第 %d 条 OOB 长度 %d 与报文数 %d 不符", c.name, i, len(st.msgs[i].OOB), n)
			}
		}
	}
	// 关掉 GSO 时一包一条，没有控制消息。
	batch := []outPkt{pktOf(p, 1200, a), pktOf(p, 1200, a)}
	st.build(batch, false)
	if len(st.msgs) != 2 || len(st.msgs[0].OOB) != 0 {
		t.Fatalf("关闭 GSO 仍在合并：%d 条", len(st.msgs))
	}
}

func TestBuildCapsSegmentsPerMessage(t *testing.T) {
	a := &net.UDPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 1000}
	buf := make([]byte, batchPktSize)
	batch := make([]outPkt, batchMax)
	for i := range batch {
		batch[i] = pktOf(&buf, 1500, a)
	}
	st := newSendState()
	st.build(batch, true)
	total := 0
	for _, n := range st.counts {
		if n > gsoMaxSegs {
			t.Fatalf("一条消息 %d 段，超过上限 %d", n, gsoMaxSegs)
		}
		total += n
	}
	if total != batchMax {
		t.Fatalf("报文数 %d，应为 %d", total, batchMax)
	}
}

// 回环上收发一批等长大包与夹杂的小包：数据报边界、内容、顺序都不能变。
func gsoRoundTrip(t *testing.T, disableGSO bool) {
	t.Helper()
	a := listenBatch(t)
	rawB, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rawB.Close() })
	_ = rawB.SetReadBuffer(4 << 20)
	if disableGSO {
		a.(*batchConn).noGSO = true
	}
	before := gsoSent.Load()
	payload := func(i int) []byte {
		size := 1200
		if i%7 == 6 {
			size = 90 // 夹一个小包，断开合并
		}
		p := bytes.Repeat([]byte{byte(i)}, size)
		p[0], p[1] = byte(i>>8), byte(i)
		return p
	}
	const total = 400
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < total; i++ {
			if _, err := a.WriteTo(payload(i), rawB.LocalAddr()); err != nil {
				return
			}
			if i%40 == 39 {
				time.Sleep(time.Millisecond)
			}
		}
	}()
	_ = rawB.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 4096)
	for i := 0; i < total; i++ {
		n, _, err := rawB.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("收到 %d/%d 个后出错：%v", i, total, err)
		}
		if !bytes.Equal(buf[:n], payload(i)) {
			t.Fatalf("第 %d 个报文不符（长度 %d，应为 %d）", i, n, len(payload(i)))
		}
	}
	<-done
	used := gsoSent.Load() - before
	switch {
	case disableGSO && used != 0:
		t.Fatalf("关闭 GSO 后仍有 %d 个报文经 GSO 发出", used)
	case !disableGSO && a.(*batchConn).noGSO:
		t.Log("内核不支持 UDP_SEGMENT，已退回 sendmmsg 且数据完整")
	case !disableGSO && used == 0:
		t.Fatal("没有任何报文经 GSO 发出")
	}
}

func TestBatchConnGSORoundTrip(t *testing.T)         { gsoRoundTrip(t, false) }
func TestBatchConnGSODisabledRoundTrip(t *testing.T) { gsoRoundTrip(t, true) }

// 忙时微合批：连续高速入队时，发送协程应能把多个报文并成一批发出（GSO 或 sendmmsg），
// 收到的内容与顺序不变；关闭微合批（对照开关）同样完整。
func TestMicroBatchKeepsOrderAndContent(t *testing.T) {
	for _, on := range []bool{true, false} {
		old := microBatch.Load()
		microBatch.Store(on)
		t.Cleanup(func() { microBatch.Store(old) })
		a := listenBatch(t)
		rawB, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rawB.Close() })
		EnlargeBuffers(rawB)
		const total = 2000
		// UDP 没有反压：2000 个 1200 字节的报文一口气发完是 2.4 MB，接收缓冲受 net.core.rmem_max
		// 限制放不到 4 MiB 的机器（缺省 212992，内核记账约装 170 个这样的报文）上会被内核丢在接收端，
		// 丢的不是被测代码。所以在途的报文不超过 window 个：仍是连续入队（一批 64 个），只是不超过
		// 最小的接收缓冲装得下的量。
		const window = 64
		var received atomic.Int64
		go func() {
			for i := 0; i < total; i++ {
				for int64(i)-received.Load() >= window {
					runtime.Gosched()
				}
				p := bytes.Repeat([]byte{byte(i)}, 1200)
				p[0], p[1] = byte(i>>8), byte(i)
				if _, err := a.WriteTo(p, rawB.LocalAddr()); err != nil {
					return
				}
			}
		}()
		_ = rawB.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 4096)
		for i := 0; i < total; i++ {
			n, _, err := rawB.ReadFromUDP(buf)
			if err != nil {
				t.Fatalf("微合批=%v：收到 %d/%d 后出错：%v", on, i, total, err)
			}
			if n != 1200 || int(buf[0])<<8|int(buf[1]) != i {
				t.Fatalf("微合批=%v：第 %d 个报文错位（长度 %d）", on, i, n)
			}
			received.Add(1)
		}
	}
}

// 中继 socket 放大缓冲后，内核给的接收缓冲应明显大于系统默认。
func TestEnlargeBuffersRaisesReceiveBuffer(t *testing.T) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	size := func() int {
		rc, _ := c.SyscallConn()
		var v int
		_ = rc.Control(func(fd uintptr) { v, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF) })
		return v
	}
	before := size()
	EnlargeBuffers(c)
	if after := size(); after <= before {
		t.Skipf("系统上限不允许放大（%d → %d）", before, after)
	}
}
