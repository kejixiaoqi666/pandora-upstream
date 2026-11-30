package protocol

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestHy2HopPorts(t *testing.T) {
	got, err := Hy2HopPorts(" 20002, 20000-20002 ,443,20001", 443)
	if err != nil || !slices.Equal(got, []int{20002, 20000, 20001}) {
		t.Fatalf("去重、去主端口、保序: %v %v", got, err)
	}
	if got, err := Hy2HopPorts("", 443); got != nil || err != nil {
		t.Fatalf("空串: %v %v", got, err)
	}
	if _, err := Hy2HopPorts("1-65535", 443); err == nil {
		t.Fatal("超过 64 个要拒绝")
	}
	if got, err := Hy2HopPorts("443-507", 443); err != nil || len(got) != MaxHy2HopPorts {
		t.Fatalf("主端口在区间里不算数: %d %v", len(got), err)
	}
}

func TestHy2HopInterval(t *testing.T) {
	for raw, want := range map[string]time.Duration{"": 0, "5s": 5 * time.Second, "1m": time.Minute, "1h": time.Hour} {
		if got, err := Hy2HopInterval(raw); err != nil || got != want {
			t.Fatalf("%q: %v %v", raw, got, err)
		}
	}
	for _, raw := range []string{"4s", "61m", "1500ms", "5500ms", "30"} {
		if _, err := Hy2HopInterval(raw); err == nil {
			t.Fatalf("%q 应拒绝", raw)
		}
	}
}

func TestNodeHopPorts(t *testing.T) {
	raw := json.RawMessage(`{"hop_ports":"20000-20001"}`)
	if got := NodeHopPorts("Hysteria2", raw, 443); !slices.Equal(got, []int{20000, 20001}) {
		t.Fatalf("hysteria2: %v", got)
	}
	if got := NodeHopPorts("tuic", raw, 443); got != nil {
		t.Fatalf("别的协议不认跳跃端口: %v", got)
	}
	if got := NodeHopPorts("hysteria2", json.RawMessage(`{"hop_ports":"x"}`), 443); got != nil {
		t.Fatalf("读不懂回 nil: %v", got)
	}
}
