package access

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// recordWindow 记 n 个不同目标并封存一个窗口，窗口结束于 end。
func recordWindow(r *Recorder, clk *fakeClock, n int, end time.Time) {
	for i := 0; i < n; i++ {
		r.Record(key(1, "h"+string(rune('a'+i))+".test"), false)
	}
	clk.t = end
	sealNow(r, end)
}

func TestPendingReturnsWindowsAfterCursorAndAckAdvances(t *testing.T) {
	r, clk, _ := newRec(t, Config{})
	recordWindow(r, clk, 2, epoch.Add(5*time.Minute))
	recordWindow(r, clk, 3, epoch.Add(10*time.Minute))

	p, err := r.Pending(DefaultPanel, 100)
	if err != nil || len(p.Windows) != 2 {
		t.Fatalf("windows=%d err=%v", len(p.Windows), err)
	}
	if len(p.Windows[0].Buckets) != 2 || len(p.Windows[1].Buckets) != 3 {
		t.Fatalf("bucket counts %d %d", len(p.Windows[0].Buckets), len(p.Windows[1].Buckets))
	}
	if p.Windows[1].End != epoch.Add(10*time.Minute).UnixMilli() || p.Cursor.Through != p.Windows[1].End {
		t.Fatalf("cursor %+v", p.Cursor)
	}
	// 没确认前再取，同样的内容（至少一次）。
	again, _ := r.Pending(DefaultPanel, 100)
	if len(again.Windows) != 2 {
		t.Fatalf("redelivery windows=%d", len(again.Windows))
	}
	if err := r.Ack(DefaultPanel, p.Cursor); err != nil {
		t.Fatal(err)
	}
	if none, _ := r.Pending(DefaultPanel, 100); len(none.Windows) != 0 {
		t.Fatalf("after ack still %d windows", len(none.Windows))
	}
	recordWindow(r, clk, 1, epoch.Add(15*time.Minute))
	next, _ := r.Pending(DefaultPanel, 100)
	if len(next.Windows) != 1 || len(next.Windows[0].Buckets) != 1 {
		t.Fatalf("next %+v", next.Windows)
	}
}

func TestPendingNeverSplitsAWindowButStopsBetweenWindows(t *testing.T) {
	r, clk, _ := newRec(t, Config{})
	recordWindow(r, clk, 3, epoch.Add(5*time.Minute))
	recordWindow(r, clk, 3, epoch.Add(10*time.Minute))
	p, _ := r.Pending(DefaultPanel, 4)
	if len(p.Windows) != 1 || len(p.Windows[0].Buckets) != 3 {
		t.Fatalf("got %d windows", len(p.Windows))
	}
	// 单个窗口超过上限也要整个交付，不能卡住。
	p, _ = r.Pending(DefaultPanel, 1)
	if len(p.Windows) != 1 || len(p.Windows[0].Buckets) != 3 {
		t.Fatalf("oversized window not delivered whole: %+v", p.Windows)
	}
}

func TestPendingCarriesGapsAndSurvivesDayChange(t *testing.T) {
	r, clk, _ := newRec(t, Config{QueueSize: 1})
	r.Record(key(1, "a.test"), false)
	r.Record(key(1, "b.test"), false) // 队列满：缺口
	clk.t = epoch.Add(5 * time.Minute)
	sealNow(r, clk.t)
	next := time.Date(2026, 11, 5, 0, 10, 0, 0, time.UTC)
	r.winStart = time.Date(2026, 11, 5, 0, 5, 0, 0, time.UTC)
	clk.t = next
	r.Record(key(2, "c.test"), true)
	sealNow(r, next)

	p, _ := r.Pending(DefaultPanel, 100)
	if len(p.Windows) != 2 {
		t.Fatalf("windows=%d", len(p.Windows))
	}
	if len(p.Windows[0].Gaps) != 1 || p.Windows[0].Gaps[0].Reason != GapQueueFull || p.Windows[0].Gaps[0].Lost != 1 {
		t.Fatalf("gaps %+v", p.Windows[0].Gaps)
	}
	if p.Windows[1].Buckets[0].UID != 2 || p.Windows[1].Buckets[0].Fail != 1 || p.Cursor.Day != "2026-11-05" {
		t.Fatalf("second window %+v cursor %+v", p.Windows[1], p.Cursor)
	}
	// 只确认第一天：下一次从第二天的窗口取起。
	first, _ := r.Pending(DefaultPanel, 1)
	if err := r.Ack(DefaultPanel, first.Cursor); err != nil {
		t.Fatal(err)
	}
	rest, _ := r.Pending(DefaultPanel, 100)
	if len(rest.Windows) != 1 || rest.Windows[0].Buckets[0].UID != 2 {
		t.Fatalf("rest %+v", rest.Windows)
	}
}

func TestPendingStopsAtIncompleteTail(t *testing.T) {
	r, clk, root := newRec(t, Config{})
	recordWindow(r, clk, 1, epoch.Add(5*time.Minute))
	path := filepath.Join(root, DefaultPanel, "2026-11-04"+fileSuffix)
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.Write([]byte{0x1f, 0x8b, 0x08, 0x00, 0x00}) // 半个成员头：正在写
	_ = f.Close()
	p, err := r.Pending(DefaultPanel, 100)
	if err != nil || len(p.Windows) != 1 {
		t.Fatalf("windows=%d err=%v", len(p.Windows), err)
	}
}

func TestSealedFileWithCorruptMemberIsSkippedAndCounted(t *testing.T) {
	r, clk, root := newRec(t, Config{})
	recordWindow(r, clk, 1, epoch.Add(5*time.Minute))
	path := filepath.Join(root, DefaultPanel, "2026-11-04"+fileSuffix)
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.Write([]byte("not gzip at all, long enough to look like garbage........"))
	_ = f.Close()
	if err := os.WriteFile(path+sumSuffix, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ := r.Pending(DefaultPanel, 100)
	if len(p.Windows) != 1 || r.Stats().ReadErrors != 1 {
		t.Fatalf("windows=%d readErrors=%d", len(p.Windows), r.Stats().ReadErrors)
	}
}

func TestAckNeverMovesBackwardsAndOtherPanelsAreIndependent(t *testing.T) {
	r, _, _ := newRec(t, Config{})
	if err := r.Ack("aaaa1111", Cursor{Through: 200, Day: "2026-11-04", Off: 9}); err != nil {
		t.Fatal(err)
	}
	if err := r.Ack("aaaa1111", Cursor{Through: 100, Day: "2026-11-04", Off: 1}); err != nil {
		t.Fatal(err)
	}
	if c := r.store.readCursor("aaaa1111"); c.Through != 200 || c.Off != 9 {
		t.Fatalf("cursor moved back: %+v", c)
	}
	if c := r.store.readCursor("bbbb2222"); c.Through != 0 {
		t.Fatalf("other panel affected: %+v", c)
	}
}
