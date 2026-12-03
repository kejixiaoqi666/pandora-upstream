package kernel

import (
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

func TestFlessTopologyConfig(t *testing.T) {
	for _, raw := range []map[string]any{
		{"topology": "unknown"},
		{"scope": "01010101010101010101010101010101"},
		{"topology": "asymmetric"},
		{"topology": "asymmetric", "scope": "00000000000000000000000000000000"},
		{"topology": "asymmetric", "scope": "bad"},
	} {
		if _, _, err := flessTopology(raw); err == nil {
			t.Fatal("不完整拓扑安全参数被接受")
		}
	}
	if topology, _, err := flessTopology(map[string]any{"topology": "asymmetric", "scope": "01010101010101010101010101010101"}); err != nil || topology != "asymmetric" {
		t.Fatal("有效拓扑被拒绝：", err)
	}
}

func TestFlessRejectsInvalidConfigTypes(t *testing.T) {
	good, _, _ := anyTLSRealityRaw(t, "decoy.example.test:443")
	good["wire_version"] = 1
	for key, value := range map[string]any{"carrier": 1, "network": true, "security": []string{"reality"}, "wire_version": 1.5, "topology": true, "scope": 123} {
		t.Run(key, func(t *testing.T) {
			raw := make(map[string]any)
			for k, v := range good {
				raw[k] = v
			}
			raw[key] = value
			if err := (&flessAdapter{}).Validate(InboundSpec{Config: core.InboundConfig{Protocol: "fless", Port: 443, Raw: raw}}); err == nil {
				t.Fatal("非法配置类型被接受")
			}
		})
	}
}
