package hy3wire

import (
	"bytes"
	"fmt"
	"testing"
	"time"
)

// fecPipe 把发端的输出收进切片，测试再挑着丢一些喂给收端。
func fecPipe(k int) (*FECEncoder, *[][]byte) {
	var wire [][]byte
	enc := NewFECEncoder(k, func(b []byte) error {
		wire = append(wire, append([]byte(nil), b...))
		return nil
	})
	return enc, &wire
}

func feedAll(t *testing.T, d *FECDecoder, wire [][]byte, drop map[int]bool) [][]byte {
	t.Helper()
	var got [][]byte
	for i, w := range wire {
		if drop[i] {
			continue
		}
		if err := d.Feed(w, func(p []byte) { got = append(got, append([]byte(nil), p...)) }); err != nil {
			t.Fatal(err)
		}
	}
	return got
}

func payloads(n int) [][]byte {
	var out [][]byte
	for i := 0; i < n; i++ {
		out = append(out, bytes.Repeat([]byte{byte(i + 1)}, 50+i*37))
	}
	return out
}

func asSet(ps [][]byte) map[string]int {
	m := map[string]int{}
	for _, p := range ps {
		m[string(p)]++
	}
	return m
}

func TestFECRecoversOneLossPerGroup(t *testing.T) {
	enc, wire := fecPipe(4)
	defer enc.Close()
	want := payloads(8)
	for _, p := range want {
		if err := enc.Send(p); err != nil {
			t.Fatal(err)
		}
	}
	// 两组各 4 个数据包 + 1 个校验包，共 10 个；每组丢一个数据包（第 1、7 个）。
	if len(*wire) != 10 {
		t.Fatalf("wire=%d", len(*wire))
	}
	d := &FECDecoder{}
	got := feedAll(t, d, *wire, map[int]bool{1: true, 7: true})
	if d.Recovered() != 2 || len(got) != 8 || fmt.Sprint(asSet(got)) != fmt.Sprint(asSet(want)) {
		t.Fatalf("recovered=%d got=%d", d.Recovered(), len(got))
	}
}

func TestFECTwoLossesInGroupNotRecoveredAndNoGarbage(t *testing.T) {
	enc, wire := fecPipe(4)
	defer enc.Close()
	want := payloads(4)
	for _, p := range want {
		_ = enc.Send(p)
	}
	d := &FECDecoder{}
	got := feedAll(t, d, *wire, map[int]bool{0: true, 2: true})
	if d.Recovered() != 0 || len(got) != 2 {
		t.Fatalf("recovered=%d got=%d", d.Recovered(), len(got))
	}
}

// 校验包先到、丢的数据包后到（乱序）：恢复只发生一次，原包晚到不再重复交。
func TestFECNoDuplicateWhenOriginalArrivesLate(t *testing.T) {
	enc, wire := fecPipe(3)
	defer enc.Close()
	for _, p := range payloads(3) {
		_ = enc.Send(p)
	}
	w := *wire
	reordered := [][]byte{w[0], w[2], w[3], w[1]} // 数据 0、2，校验，数据 1 晚到
	d := &FECDecoder{}
	got := feedAll(t, d, reordered, nil)
	if d.Recovered() != 1 || len(got) != 3 {
		t.Fatalf("recovered=%d got=%d", d.Recovered(), len(got))
	}
}

// 组没满时 FECFlushAfter 后补发校验包，突发结束的尾包也能恢复。
func TestFECFlushProtectsTail(t *testing.T) {
	var mu = make(chan struct{}, 1)
	var wire [][]byte
	enc := NewFECEncoder(8, func(b []byte) error {
		wire = append(wire, append([]byte(nil), b...))
		select {
		case mu <- struct{}{}:
		default:
		}
		return nil
	})
	defer enc.Close()
	_ = enc.Send([]byte("only-one"))
	_ = enc.Send([]byte("and-two"))
	deadline := time.After(time.Second)
	for {
		enc.mu.Lock()
		n := len(wire)
		enc.mu.Unlock()
		if n == 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("没有补发校验包，wire=%d", n)
		case <-time.After(5 * time.Millisecond):
		}
	}
	d := &FECDecoder{}
	got := feedAll(t, d, wire, map[int]bool{1: true})
	if d.Recovered() != 1 || len(got) != 2 || string(got[1]) != "and-two" {
		t.Fatalf("recovered=%d got=%q", d.Recovered(), got)
	}
}

func TestFECRejectsMalformed(t *testing.T) {
	d := &FECDecoder{}
	noop := func([]byte) {}
	for _, b := range [][]byte{{1, 2}, {0, 0, 0xFF, 0}, {0, 0, 0xFF, 99}, {0, 0, 40, 0}} {
		if err := d.Feed(b, noop); err == nil {
			t.Fatalf("%v accepted", b)
		}
	}
	enc := NewFECEncoder(4, func([]byte) error { return nil })
	defer enc.Close()
	if err := enc.Send(make([]byte, fecMaxDatagram)); err != ErrFECTooLarge {
		t.Fatalf("too large: %v", err)
	}
}

func TestParseFECParam(t *testing.T) {
	for in, want := range map[string]int{"": 8, "k=4": 4, "k=1": 2, "k=99": 32, "junk": 8, " k=16 ": 16} {
		if got := ParseFECParam(in); got != want {
			t.Fatalf("%q -> %d want %d", in, got, want)
		}
	}
	if FormatFECParam(8) != "k=8" {
		t.Fatal("format")
	}
}

func BenchmarkFECSend1200(b *testing.B) {
	enc := NewFECEncoder(8, func([]byte) error { return nil })
	defer enc.Close()
	p := make([]byte, 1200)
	b.SetBytes(1200)
	b.ReportAllocs()
	for b.Loop() {
		_ = enc.Send(p)
	}
}

func BenchmarkFECFeed1200(b *testing.B) {
	enc, wire := fecPipe(8)
	for i := 0; i < 8; i++ {
		_ = enc.Send(make([]byte, 1200))
	}
	enc.Close()
	d := &FECDecoder{}
	noop := func([]byte) {}
	b.SetBytes(1200 * 8)
	b.ReportAllocs()
	var group uint16
	for b.Loop() {
		group++
		for _, w := range *wire {
			w[0], w[1] = byte(group>>8), byte(group)
			_ = d.Feed(w, noop)
		}
	}
}
