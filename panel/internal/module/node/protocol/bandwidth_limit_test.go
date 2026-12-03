package protocol

import (
	"encoding/json"
	"slices"
	"testing"
)

// 每个协议都收 bandwidth_limit_mbps（表单高级参数、数字类型）；取值口径与节点端 nodeBandwidthMbps 一致。
func TestBandwidthLimitAllProtocols(t *testing.T) {
	for _, s := range Schemas() {
		if !slices.Contains(s.AllowedProperties, BandwidthLimitKey) {
			t.Errorf("%s 的 schema 没有 %s", s.NodeType, BandwidthLimitKey)
		}
		if s.PropertyTypes[BandwidthLimitKey] != "number" {
			t.Errorf("%s 的 %s 应是数字类型", s.NodeType, BandwidthLimitKey)
		}
		found := false
		for _, f := range s.Fields {
			if f.Path == BandwidthLimitKey {
				found = f.Advanced
			}
		}
		if !found {
			t.Errorf("%s 的表单里 %s 应是高级参数", s.NodeType, BandwidthLimitKey)
		}
	}

	for _, tc := range []struct {
		value any
		bad   bool
	}{
		{value: nil},
		{value: 1},
		{value: 300},
		{value: BandwidthLimitMax},
		{value: 0, bad: true},
		{value: -5, bad: true},
		{value: 1.5, bad: true},
		{value: BandwidthLimitMax + 1, bad: true},
		{value: "300", bad: true},
	} {
		raw, _ := json.Marshal(map[string]any{"cipher": "aes-256-gcm", BandwidthLimitKey: tc.value})
		_, fields := Validate("shadowsocks", 8388, raw)
		_, flagged := fields["protocol_config."+BandwidthLimitKey]
		if flagged != tc.bad || (!tc.bad && len(fields) > 0) {
			t.Errorf("%s=%v：错误字段 %v，期望拒绝=%v", BandwidthLimitKey, tc.value, fields, tc.bad)
		}
	}
}

// bandwidth_limit_mbps 原样进配置文档顶层（节点端编排层读）。
func TestBandwidthLimitKernelConfigPassThrough(t *testing.T) {
	doc := KernelConfig("vless", map[string]any{"network": "tcp", BandwidthLimitKey: float64(300)})
	if doc[BandwidthLimitKey] != float64(300) {
		t.Fatalf("配置文档应原样带 %s：%v", BandwidthLimitKey, doc)
	}
}
