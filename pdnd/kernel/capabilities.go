package kernel

import (
	"strings"

	"github.com/aegispanel/nodeapi/protocols"
)

// Capability describes a protocol surface that is owned by Pandora
// NativeCore. It is deliberately a data type rather than a UI-specific
// response so the panel, node diagnostics and future clients can consume the
// same source of truth.
type Capability struct {
	Protocol   string   `json:"protocol"`
	Status     string   `json:"status"`
	Networks   []string `json:"networks,omitempty"`
	Security   []string `json:"security,omitempty"`
	Features   []string `json:"features,omitempty"`
	Boundaries []string `json:"boundaries,omitempty"`
}

// 抗主动探测相关的 feature：
//   - reality-dest-fallback：REALITY 认证判定之前被拒的连接整个转给 dest（与
//     上游 XTLS/REALITY 一致）。
//   - probe-fallback：入站 raw 认可可选的 `fallback`（"host:port"），认证失败
//     转给它；没配时回中性 404。面板据此决定能不能下发该字段。
//
// NativeCapabilities returns a deterministic copy of the verified NativeCore
// matrix. Callers may mutate the returned slices without changing the global
// registry. A boundary is listed explicitly when a similar-looking transport
// is intentionally rejected rather than silently delegated to a third-party
// core. The data comes from nodeapi/protocols (the single source of truth).
// hy3、fless、fraw 于 2026-11-15 转正；投放仍受面板 proto_*_v1 能力门禁约束。
// NativeCapabilities 返回 nodeapi/protocols 描述文件里的全部协议，不按 status 过滤。
func NativeCapabilities() []Capability {
	described := protocols.All()
	capabilities := make([]Capability, len(described))
	for i, p := range described {
		capabilities[i] = Capability{Protocol: p.Name, Status: p.Status, Networks: p.Networks, Security: p.Security, Features: p.Features, Boundaries: p.Boundaries}
	}
	return capabilities
}

// NativeCapabilityFor returns the capability for a protocol, accepting the
// panel alias "ss" for Shadowsocks. The returned value is a copy.
func NativeCapabilityFor(protocol string) (Capability, bool) {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	if protocol == "ss" {
		protocol = "shadowsocks"
	}
	for _, capability := range NativeCapabilities() {
		if capability.Protocol == protocol {
			return capability, true
		}
	}
	return Capability{}, false
}

// NativeCapabilityReport is the stable envelope used by diagnostics and the
// future panel capability endpoint.
type NativeCapabilityReport struct {
	Kernel       string       `json:"kernel"`
	Capabilities []Capability `json:"capabilities"`
}

// BuildNativeCapabilityReport 生成能力矩阵报告，不暴露适配器实例。
func BuildNativeCapabilityReport() NativeCapabilityReport {
	return NativeCapabilityReport{Kernel: "pandora-native", Capabilities: NativeCapabilities()}
}
