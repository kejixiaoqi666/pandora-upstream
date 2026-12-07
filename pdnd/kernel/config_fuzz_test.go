package kernel

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/confnum"
	"github.com/aegispanel/nodeagent/internal/jsoncheck"
)

// FuzzConfigNumberAndEnvelopeLimit 对 UseNumber 解码后的 json.Number 限速、带宽、时长配置做模糊测试。
func FuzzConfigNumberAndEnvelopeLimit(f *testing.F) {
	f.Add(`{"speed_limit_kbps":1000,"bandwidth_limit_mbps":500,"up_mbps":"100","heartbeat":"15s","tls":true}`)
	f.Add(`{"speed_limit_kbps":1e30,"bandwidth_limit_mbps":999999999999999999999,"up_mbps":"NaN"}`)
	f.Add(`{"speed_limit_kbps":"100","a":1,"a":2}`)

	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 16*1024 {
			return
		}
		_ = jsoncheck.Object([]byte(raw))

		dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
		dec.UseNumber()
		var m map[string]any
		if dec.Decode(&m) != nil || m == nil {
			return
		}
		cfg := &core.InboundConfig{Raw: m}
		_ = nodeSpeedCapKbps(cfg)
		_ = nodeBandwidthMbps(cfg)
		for _, v := range m {
			_, _ = confnum.Int64(v)
			_, _ = confnum.Int(v)
			_, _ = confnum.Float64(v)
			_, _ = confnum.Duration(v)
			_, _ = confnum.Truthy(v)
		}
	})
}
