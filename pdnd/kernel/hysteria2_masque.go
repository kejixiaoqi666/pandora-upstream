package kernel

import (
	"fmt"
	"strings"

	hy2 "github.com/aegispanel/nodeagent/internal/nativewire/hysteria2"
	"github.com/aegispanel/nodeagent/kernel/base"
)

// hysteria2MASQUEMode 读可选的 hy3_mode：turbo（缺省，hy2 / HY3 能力位协商）、
// masque（只接标准 RFC 9298 CONNECT-UDP）、auto（两种都接）。标准 MASQUE 客户端
// 不会混淆，开了 obfs 的入站配 masque 等于谁也连不上，直接报错。
func hysteria2MASQUEMode(raw map[string]any) (hy2.MASQUEMode, error) {
	var mode hy2.MASQUEMode
	switch value := strings.ToLower(strings.TrimSpace(base.RawString(raw, "hy3_mode"))); value {
	case "", "turbo":
		return hy2.MASQUEOff, nil
	case "masque":
		mode = hy2.MASQUEOnly
	case "auto":
		mode = hy2.MASQUEAuto
	default:
		return 0, fmt.Errorf("hysteria2 hy3_mode must be turbo, masque or auto, got %q", value)
	}
	if typ, _, _ := hysteria2Obfs(raw); typ != "" {
		return 0, fmt.Errorf("hysteria2 hy3_mode %s conflicts with obfs %s", base.RawString(raw, "hy3_mode"), typ)
	}
	return mode, nil
}
