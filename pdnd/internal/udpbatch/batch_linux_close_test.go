//go:build linux

package udpbatch

import (
	"testing"
	"time"
)

// 收尾包（SCTP 的 SHUTDOWN / ABORT）在发送队里的时候，ICE / DTLS 把写期限设成「现在」：
// 这些包仍要发出去，不能因为底层 socket 的写期限已过而 i/o timeout 丢掉。
func TestBatchConnWriteDeadlineDoesNotDropQueued(t *testing.T) {
	old := microBatch.Load()
	microBatch.Store(true) // 微合批把包在队里多留一会儿，正是这个窗口
	t.Cleanup(func() { microBatch.Store(old) })

	a, b := listenBatch(t), listenBatch(t)
	buf := make([]byte, 2048)
	for round := 0; round < 40; round++ {
		const burst = 4
		for i := 0; i < burst; i++ {
			if _, err := a.WriteTo([]byte{byte(round), byte(i)}, b.LocalAddr()); err != nil {
				t.Fatal(err)
			}
		}
		_ = a.SetWriteDeadline(time.Now().Add(-time.Second))
		_ = a.SetDeadline(time.Now().Add(-time.Second))
		_ = b.SetReadDeadline(time.Now().Add(2 * time.Second))
		for i := 0; i < burst; i++ {
			if _, _, err := b.ReadFrom(buf); err != nil {
				t.Fatalf("第 %d 轮收到 %d/%d 个后出错：%v", round, i, burst, err)
			}
		}
		_ = a.SetDeadline(time.Time{})
	}
}

// Close 之前入队的包要先发完再关 socket。
func TestBatchConnCloseFlushesQueuedPackets(t *testing.T) {
	old := microBatch.Load()
	microBatch.Store(true)
	t.Cleanup(func() { microBatch.Store(old) })

	b := listenBatch(t)
	buf := make([]byte, 2048)
	for round := 0; round < 20; round++ {
		a := listenBatch(t)
		const burst = 4
		for i := 0; i < burst; i++ {
			if _, err := a.WriteTo([]byte{byte(round), byte(i)}, b.LocalAddr()); err != nil {
				t.Fatal(err)
			}
		}
		_ = a.Close()
		_ = b.SetReadDeadline(time.Now().Add(2 * time.Second))
		for i := 0; i < burst; i++ {
			if _, _, err := b.ReadFrom(buf); err != nil {
				t.Fatalf("第 %d 轮 Close 后收到 %d/%d 个就出错：%v", round, i, burst, err)
			}
		}
	}
}
