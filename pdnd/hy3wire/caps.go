// Package hy3wire 定义 HY3 的能力协商。
//
// HY3 不换线格式：认证端点、帧类型、TCP 请求与 UDP datagram 都与 HY2 一致，
// 只在 /auth 的请求与响应里各加一个 Hysteria-Caps 头。不认这个头的 HY2
// 客户端会忽略它，行为与原来完全一样；两侧都声明同一能力时才启用。
package hy3wire

import (
	"fmt"
	"strings"
)

const (
	// HeaderCaps 是客户端能力位与服务端生效能力位，逗号分隔。
	HeaderCaps = "Hysteria-Caps"
	// HeaderBW 是服务端认可的带宽（bps）。客户端声明只作提示，
	// 实际以服务端策略与节点带宽为准。
	HeaderBW = "Hysteria-BW"
)

// Capability 是能力位集合。未知位在协商时自然被忽略。
type Capability uint32

const (
	// CapAdaptiveCC 表示按实测丢包与吞吐闭环调整 Brutal 速率。
	CapAdaptiveCC Capability = 1 << iota
	// CapObfs2 表示 AEAD 混淆与包长分档（HY3 第二阶段）。
	CapObfs2
	// CapFEC 表示前向纠错。
	CapFEC
	// CapMultipath 表示多路径冗余。
	CapMultipath
	// CapPortPool 表示服务端下发端口池令牌。
	CapPortPool
	// CapTCPFallback 表示 UDP 不可用时回落 TCP 承载。
	CapTCPFallback
)

var capNames = []struct {
	bit  Capability
	name string
}{
	{CapAdaptiveCC, "adaptive-cc"},
	{CapObfs2, "obfs2"},
	{CapFEC, "fec"},
	{CapMultipath, "mp"},
	{CapPortPool, "portpool"},
	{CapTCPFallback, "tcp-fallback"},
}

var capByName = func() map[string]Capability {
	m := make(map[string]Capability, len(capNames))
	for _, item := range capNames {
		m[item.name] = item.bit
	}
	return m
}()

// ParseCaps 解析能力位，未知名称忽略。用于读取客户端声明。
func ParseCaps(value string) Capability {
	var caps Capability
	for _, part := range splitCaps(value) {
		caps |= capByName[part]
	}
	return caps
}

// ParseCapsStrict 解析能力位，遇到未知名称报错。用于节点配置校验，
// 避免拼错的名字被静默忽略、以为开了其实没开。
func ParseCapsStrict(value string) (Capability, error) {
	var caps Capability
	for _, part := range splitCaps(value) {
		bit, ok := capByName[part]
		if !ok {
			return 0, fmt.Errorf("unknown hy3 capability %q", part)
		}
		caps |= bit
	}
	return caps, nil
}

// String 按固定顺序输出能力位，两侧协商结果可以直接比较。
func (c Capability) String() string {
	var parts []string
	for _, item := range capNames {
		if c&item.bit != 0 {
			parts = append(parts, item.name)
		}
	}
	return strings.Join(parts, ",")
}

// Has 判断某一能力是否在集合里。
func (c Capability) Has(bit Capability) bool { return c&bit != 0 }

func splitCaps(value string) []string {
	parts := strings.Split(value, ",")
	out := parts[:0]
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
