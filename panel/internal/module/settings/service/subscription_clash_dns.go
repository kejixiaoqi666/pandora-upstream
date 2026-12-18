package service

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"go.yaml.in/yaml/v3"
)

// Clash Meta 自定义 dns 段（settings 键 subscription.clash_meta_dns）：后台「订阅附加设置」里填，空 = 用内置模板
// （A/B 由 clash_fake_ip 决定）；非空时 Clash Meta 订阅的 dns 段（enable、ipv6 之后）整段换成它，改了立即对下一次拉取生效，不用发版。
//
// 填错会让全站 Clash Meta 订阅加载失败，所以保存前在这里挡：必须是 YAML 映射、键顶格写、不用 Tab；
// enable、ipv6 由模板固定写，proxy-server-nameserver-policy 由面板按伪装域名生成，这三个键不让填（重复键会让客户端拒收整份配置）；
// 必须有 nameserver（不写时部分安卓客户端自己补明文的境外 DNS）；enhanced-mode 只收 redir-host / fake-ip / normal。
const (
	keySubscriptionClashMetaDNS = "subscription.clash_meta_dns"
	// ClashMetaDNSMaxBytes 是自定义 dns 段的长度上限（内置模板 B 连同直连后缀约 5KB）
	ClashMetaDNSMaxBytes = 16 << 10
)

// clashMetaDNSReserved 是模板或面板自己写的键，后台不能再填。
var clashMetaDNSReserved = map[string]string{
	"enable":                         "enable 由模板固定写，不用填",
	"ipv6":                           "ipv6 由模板固定写，不用填",
	"proxy-server-nameserver-policy": "proxy-server-nameserver-policy 由面板按伪装域名生成，不用填",
}

var clashMetaEnhancedModes = map[string]bool{"redir-host": true, "fake-ip": true, "normal": true}

func clashMetaDNSInvalid(msg string) error {
	return errs.Invalid(map[string]string{"clash_meta_dns": msg})
}

// normalizeClashMetaDNS 统一换行、去掉首尾空行，并校验；空串表示用内置模板。
func normalizeClashMetaDNS(text string) (string, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.Trim(text, "\n")
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	if len(text) > ClashMetaDNSMaxBytes {
		return "", clashMetaDNSInvalid(fmt.Sprintf("自定义 DNS 段不能超过 %d KB", ClashMetaDNSMaxBytes>>10))
	}
	if strings.ContainsRune(text, '\t') {
		return "", clashMetaDNSInvalid("YAML 不能用 Tab 缩进，请改成空格")
	}
	if strings.Contains(text, "{{") {
		return "", clashMetaDNSInvalid("不能包含 {{ }} 占位写法")
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if line[0] == ' ' {
			// 第一条有效行就缩进，说明整段带着 dns: 下的缩进粘进来了
			return "", clashMetaDNSInvalid("键要顶格写（不带 dns: 那一行，也不要整体缩进）")
		}
		break
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return "", clashMetaDNSInvalid("不是合法的 YAML：" + err.Error())
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return "", clashMetaDNSInvalid("要写成「键: 值」的映射，如 nameserver: [...]")
	}
	root := doc.Content[0]
	seen := map[string]bool{}
	hasNameserver := false
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		key := k.Value
		if key == "dns" {
			return "", clashMetaDNSInvalid("不要写 dns: 这一行，直接写它下面的键")
		}
		if msg, ok := clashMetaDNSReserved[key]; ok {
			return "", clashMetaDNSInvalid(msg)
		}
		if seen[key] {
			return "", clashMetaDNSInvalid("键 " + key + " 重复了")
		}
		seen[key] = true
		switch key {
		case "enhanced-mode":
			if v.Kind != yaml.ScalarNode || !clashMetaEnhancedModes[v.Value] {
				return "", clashMetaDNSInvalid("enhanced-mode 只能是 redir-host、fake-ip 或 normal")
			}
		case "nameserver":
			if v.Kind != yaml.SequenceNode || len(v.Content) == 0 {
				return "", clashMetaDNSInvalid("nameserver 要写成非空列表")
			}
			hasNameserver = true
		}
	}
	if !hasNameserver {
		return "", clashMetaDNSInvalid("必须写 nameserver（不写时部分客户端会改用明文的境外 DNS）")
	}
	return text, nil
}

// clashMetaDNSDigest 是审计里代替原文的摘要（原文最长 16KB，前后两份会超过审计 data 的上限）。
func clashMetaDNSDigest(text string) string {
	if text == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
