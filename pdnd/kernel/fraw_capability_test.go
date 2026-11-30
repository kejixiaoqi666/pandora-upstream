package kernel

import (
	"slices"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 三协议转正后（docs/protocols/integration.md）必须同时进入能力矩阵与默认注册表，
// 并由 hysteria2 实现以 hy3 名义提供；面板靠节点 Hello 的 proto_*_v1 门禁投放。
func TestThreeProtocolsRegisteredAndPublished(t *testing.T) {
	registry := NewDefaultAdapterRegistry()
	for _, protocol := range []string{"hy3", "fless", "fraw"} {
		if _, ok := NativeCapabilityFor(protocol); !ok {
			t.Fatalf("%s 不在能力矩阵", protocol)
		}
		if !slices.Contains(registry.Types(), protocol) {
			t.Fatalf("%s 未注册", protocol)
		}
	}
	hy3, _ := newHY3Adapter(InboundSpec{})
	if hy3.Protocol() != "hy3" {
		t.Fatalf("hy3 适配器报告协议 %q", hy3.Protocol())
	}
	// hy3 适配器只收 protocol=hy3 的配置，hysteria2 的配置交给它要拒绝（反之亦然）
	spec := InboundSpec{Config: core.InboundConfig{Protocol: "hysteria2", Port: 443}}
	if err := hy3.Validate(spec); err == nil {
		t.Fatal("hy3 适配器收了 hysteria2 配置")
	}
	if err := ValidateNativeCapabilityMatrix(registry); err != nil {
		t.Fatalf("能力矩阵与注册表不一致: %v", err)
	}
}
