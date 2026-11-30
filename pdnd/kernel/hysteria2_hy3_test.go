package kernel

import (
	"strings"
	"testing"

	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/sagernet/sing-quic/hysteria"
)

func TestHysteria2ClientBandwidthCap(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
		want uint64
		err  string
	}{
		{"缺省", map[string]any{}, 0, ""},
		{"100 Mbps", map[string]any{"bandwidth_cap_mbps": 100}, 100 * hysteria.MbpsToBps, ""},
		{"零等于不限", map[string]any{"bandwidth_cap_mbps": 0}, 0, ""},
		{"浮点形态", map[string]any{"bandwidth_cap_mbps": float64(50)}, 50 * hysteria.MbpsToBps, ""},
		{"负数", map[string]any{"bandwidth_cap_mbps": -1}, 0, "non-negative"},
		{"不是数字", map[string]any{"bandwidth_cap_mbps": "x"}, 0, "non-negative"},
		{"与强制 BBR 互斥", map[string]any{"bandwidth_cap_mbps": 100, "ignore_client_bandwidth": true}, 0, "conflicts with ignore_client_bandwidth"},
	}
	for _, tc := range cases {
		got, err := hysteria2ClientBandwidthCap(tc.raw)
		if tc.err == "" {
			if err != nil || got != tc.want {
				t.Fatalf("%s: got=%v err=%v", tc.name, got, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Fatalf("%s: 应报 %q，实际 %v", tc.name, tc.err, err)
		}
	}
}

func TestHysteria2AdaptiveBrutal(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
		want bool
		err  string
	}{
		{"缺省关", map[string]any{}, false, ""},
		{"开", map[string]any{"adaptive_brutal": true}, true, ""},
		{"显式关", map[string]any{"adaptive_brutal": false}, false, ""},
		{"不是布尔", map[string]any{"adaptive_brutal": "yes"}, false, "must be a boolean"},
		{"与强制 BBR 互斥", map[string]any{"adaptive_brutal": true, "ignore_client_bandwidth": true}, false, "conflicts with ignore_client_bandwidth"},
	}
	for _, tc := range cases {
		got, err := hysteria2AdaptiveBrutal(tc.raw)
		if tc.err == "" {
			if err != nil || got != tc.want {
				t.Fatalf("%s: got=%v err=%v", tc.name, got, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Fatalf("%s: 应报 %q，实际 %v", tc.name, tc.err, err)
		}
	}
}

func TestHysteria2ServerCaps(t *testing.T) {
	if got, err := hysteria2ServerCaps(map[string]any{}); err != nil || got != 0 {
		t.Fatalf("缺省 caps=%v err=%v", got, err)
	}
	got, err := hysteria2ServerCaps(map[string]any{"hy3_caps": "adaptive-cc, portpool"})
	if err != nil {
		t.Fatal(err)
	}
	want := hy3wire.CapAdaptiveCC | hy3wire.CapPortPool
	if got != want {
		t.Fatalf("caps=%v want=%v", got, want)
	}
	if _, err := hysteria2ServerCaps(map[string]any{"hy3_caps": "adaptive-cc,typo"}); err == nil ||
		!strings.Contains(err.Error(), "unknown hy3 capability") {
		t.Fatalf("未知能力应报错，实际 %v", err)
	}
}
