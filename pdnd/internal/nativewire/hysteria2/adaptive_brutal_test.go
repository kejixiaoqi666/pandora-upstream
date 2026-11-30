package hysteria2

import (
	"testing"
	"time"
)

var testNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

func TestDecideBrutalCutsWhenQueueFull(t *testing.T) {
	// 基准 10ms、当前 350ms，稳定值等于当前目标：队列灌满，1000 降到 700。
	target, stable, apply := decideBrutal(100e6, 1000e6, 1e6, 100e6,
		350*time.Millisecond, 10*time.Millisecond, testNow, testNow)
	if !apply || target != 70e6 || stable != 70e6 {
		t.Fatalf("target=%d stable=%d apply=%v, want 70000000 70000000 true", target, stable, apply)
	}
}

func TestDecideBrutalProbeFailFallsBackToStable(t *testing.T) {
	// 试探把目标抬到 110，探测打满队列：回落到稳定值 100，不再乘 0.7。
	target, stable, apply := decideBrutal(110e6, 1000e6, 1e6, 100e6,
		350*time.Millisecond, 10*time.Millisecond, testNow, testNow)
	if !apply || target != 100e6 || stable != 100e6 {
		t.Fatalf("target=%d stable=%d apply=%v, want 100000000 100000000 true", target, stable, apply)
	}
}

func TestDecideBrutalIgnoresSmallRTTGrowth(t *testing.T) {
	// 2 倍基准且只多 15ms：不算拥塞。
	target, _, apply := decideBrutal(100e6, 1000e6, 1e6, 100e6,
		30*time.Millisecond, 15*time.Millisecond, testNow, testNow)
	if apply || target != 100e6 {
		t.Fatalf("target=%d apply=%v, want 100000000 false", target, apply)
	}
}

func TestDecideBrutalFloor(t *testing.T) {
	// 已经在下限，不再降。
	target, _, apply := decideBrutal(5e6, 1000e6, 5e6, 5e6,
		500*time.Millisecond, 10*time.Millisecond, testNow, testNow)
	if apply || target != 5e6 {
		t.Fatalf("target=%d apply=%v, want 5000000 false", target, apply)
	}
	// 降到地板以下时夹住。
	target, stable, apply := decideBrutal(6e6, 1000e6, 5e6, 6e6,
		500*time.Millisecond, 10*time.Millisecond, testNow, testNow)
	if !apply || target != 5e6 || stable != 5e6 {
		t.Fatalf("target=%d stable=%d apply=%v, want 5000000 5000000 true", target, stable, apply)
	}
}

func TestDecideBrutalProbe(t *testing.T) {
	// RTT 正常、未到试探时间：不动。
	target, _, apply := decideBrutal(50e6, 100e6, 1e6, 50e6,
		10*time.Millisecond, 10*time.Millisecond, testNow, testNow.Add(time.Minute))
	if apply || target != 50e6 {
		t.Fatalf("未到试探时间 target=%d apply=%v", target, apply)
	}
	// 到点：+10%。
	target, stable, apply := decideBrutal(50e6, 100e6, 1e6, 50e6,
		10*time.Millisecond, 10*time.Millisecond, testNow, testNow.Add(-time.Second))
	if !apply || target != 55e6 || stable != 50e6 {
		t.Fatalf("试探 target=%d stable=%d apply=%v, want 55000000 50000000 true", target, stable, apply)
	}
	// 已达声明值：不再探。
	target, _, apply = decideBrutal(100e6, 100e6, 1e6, 100e6,
		10*time.Millisecond, 10*time.Millisecond, testNow, testNow.Add(-time.Second))
	if apply || target != 100e6 {
		t.Fatalf("达上限 target=%d apply=%v", target, apply)
	}
}
