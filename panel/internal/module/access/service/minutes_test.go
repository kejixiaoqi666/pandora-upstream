package service

import (
	"testing"
	"time"
)

func TestBitmapMarkAndSpans(t *testing.T) {
	var b bitmap
	day := "2026-11-05"
	at := func(h, m int) time.Time { return time.Date(2026, 11, 5, h, m, 0, 0, time.UTC) }
	b.markBucket(day, at(3, 5), at(3, 7))
	b.markBucket(day, at(20, 0), at(20, 0))
	// 跨度超过上限只标首末
	b.markBucket(day, at(10, 0), at(11, 0))
	// 落在当天之外的夹到两端
	b.markBucket(day, at(0, 0).Add(-time.Hour), at(0, 0).Add(-time.Hour))
	b.markBucket(day, at(23, 59).Add(time.Hour), at(23, 59).Add(time.Hour))
	l := b.list()
	// 8 个分钟，每个大端 uint16；第二个是 185 = 0x00b9
	if len(l) != 16 || l[0] != 0 || l[1] != 0 || l[2] != 0 || l[3] != 185 {
		t.Fatalf("应是 8 个升序的大端 uint16，得 %v", l)
	}
	got := SpansFromMinutes(l)
	want := []Span{{0, 0}, {185, 187}, {600, 600}, {660, 660}, {1200, 1200}, {1439, 1439}}
	if len(got) != len(want) {
		t.Fatalf("区间 %v，要 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("区间 %v，要 %v", got, want)
		}
	}
	for name, bad := range map[string][]byte{"奇数长度": {0, 1, 2}, "越界": {0x05, 0xa0}, "不升序": {0, 5, 0, 5}} {
		if SpansFromMinutes(bad) != nil {
			t.Fatalf("%s 应返回空", name)
		}
	}
	if SpansFromMinutes(nil) != nil {
		t.Fatal("空列表应返回空")
	}
}
