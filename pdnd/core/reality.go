package core

import (
	"net"
	"strings"
)

// InboundRealityTarget 返回 security=reality 入站的目标站 dest（host:port）与自测用的 SNI：
// server_names 的第一项（规整成小写、去掉结尾的点），没有就用 dest 的主机部分。
// 不是 REALITY、dest 为空或不是 host:port 时 ok 为假。键的口径见 pdnd-node-panel-config-keys 规则文件。
func InboundRealityTarget(raw map[string]any) (dest, serverName string, ok bool) {
	security, _ := raw["security"].(string)
	if !strings.EqualFold(strings.TrimSpace(security), "reality") {
		return "", "", false
	}
	dest, _ = raw["dest"].(string)
	dest = strings.TrimSpace(dest)
	host, _, err := net.SplitHostPort(dest)
	if dest == "" || err != nil {
		return "", "", false
	}
	switch names := raw["server_names"].(type) {
	case []any:
		for _, item := range names {
			if s, _ := item.(string); strings.TrimSpace(s) != "" {
				serverName = s
				break
			}
		}
	case []string:
		for _, s := range names {
			if strings.TrimSpace(s) != "" {
				serverName = s
				break
			}
		}
	case string:
		serverName = names
	}
	serverName = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(serverName), "."))
	if serverName == "" {
		serverName = host
	}
	return dest, serverName, true
}
