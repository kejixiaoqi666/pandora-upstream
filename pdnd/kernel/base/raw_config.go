package base

import (
	"fmt"
	"github.com/aegispanel/nodeagent/internal/confnum"
	"strings"
)

func RawValue(raw map[string]any, key string) any {
	if value, ok := raw[key]; ok {
		return value
	}
	camel := strings.ReplaceAll(key, "_", "")
	for candidate, value := range raw {
		if strings.EqualFold(strings.ReplaceAll(candidate, "_", ""), camel) {
			return value
		}
	}
	return nil
}

func RawString(raw map[string]any, key string) string {
	value, _ := RawValue(raw, key).(string)
	return strings.TrimSpace(value)
}

// RawInt 读一个整数字段，数值形态的归一见 confnum。
func RawInt(value any) (int, bool) {
	return confnum.Int(value)
}

func StringValue(v any) string {
	s, _ := v.(string)
	return s
}

func StringList(v any) ([]string, error) {
	switch value := v.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			return nil, nil
		}
		return []string{value}, nil
	case []string:
		return append([]string(nil), value...), nil
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("列表包含非字符串或空值")
			}
			out = append(out, s)
		}
		return out, nil
	default:
		if v == nil {
			return nil, nil
		}
		return nil, fmt.Errorf("必须是字符串或字符串列表")
	}
}

// IsConfigEnvelopeKey 报告键是不是面板配置文档里节点编排层的公共键（入站端口与监听地址、协议摘要标记、
// 分流），而不是协议参数。按白名单严格校验参数的适配器（fless、fraw）用它放行这些键。
func IsConfigEnvelopeKey(key string) bool {
	switch key {
	case "server_port", "listen_ip", "protocol", "outbounds", "routes", "final", "rule_sets", "speed_limit_kbps", "bandwidth_limit_mbps":
		return true
	}
	return false
}
