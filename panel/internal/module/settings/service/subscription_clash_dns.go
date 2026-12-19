package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"go.yaml.in/yaml/v3"
)

// Clash Meta 自定义 dns 段（settings 键 subscription.clash_meta_dns）：后台「模板与域名」页填，空 = 用内置模板
// （A/B 由 clash_fake_ip 决定）；非空时 Clash Meta 订阅 dns 段里 enable、ipv6 之后的部分整段换成它，下一次拉取生效。
//
// 渲染时把它逐行缩进两格塞到 dns: 下面（render.indentClashMetaDNS），只有顶层是块式映射时这样拼才还是同一份 YAML：
// 顶层写成 {nameserver: [...]} 这类流式映射也是合法的独立 YAML，缩进后却会让整份订阅解析失败。所以保存时不存原文，
// 先解析、校验，再重新编码成顶层块式、两格缩进的 YAML 存下（后台看到的是整理后的写法），渲染只认这种形状。
//
// 填错会让全站 Clash Meta 订阅加载失败，保存前在这里挡：enable、ipv6 由模板固定写，proxy-server-nameserver-policy 由面板
// 按伪装域名生成，这三个键不让填（重复键会让客户端拒收整份配置）；必须有 nameserver（不写时部分安卓客户端自己补明文的
// 境外 DNS）与 proxy-server-nameserver（面板给有伪装域名的用户写 proxy-server-nameserver-policy，mihomo 见到它而
// proxy-server-nameserver 为空时拒收整份配置，v1.19.34 实测）；enhanced-mode 只收 redir-host / fake-ip / normal。
const (
	keySubscriptionClashMetaDNS = "subscription.clash_meta_dns" // string，缺省空，规范化后不超过 ClashMetaDNSMaxBytes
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

// normalizeClashMetaDNS 校验后台填的 dns 段，返回要存的规范写法（顶层块式映射、两格缩进、末尾无换行）；空白表示用内置模板。
func normalizeClashMetaDNS(text string) (string, error) {
	text = strings.Trim(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	if len(text) > ClashMetaDNSMaxBytes {
		return "", clashMetaDNSInvalid(fmt.Sprintf("自定义 DNS 段不能超过 %d KB", ClashMetaDNSMaxBytes>>10))
	}
	if strings.ContainsRune(text, '\t') {
		return "", clashMetaDNSInvalid("YAML 不能用 Tab 缩进，请改成空格")
	}
	dec := yaml.NewDecoder(strings.NewReader(text))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return "", clashMetaDNSInvalid("不是合法的 YAML：" + err.Error())
	}
	// Decode 只读第一份文档，后面的 --- 会被悄悄丢掉
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case err == nil:
		return "", clashMetaDNSInvalid("只能写一份 YAML，不要用 --- 分成几段")
	case !errors.Is(err, io.EOF):
		return "", clashMetaDNSInvalid("不是合法的 YAML：" + err.Error())
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return "", clashMetaDNSInvalid("要写成「键: 值」的映射，如 nameserver: [...]")
	}
	root := doc.Content[0]
	if err := checkClashMetaDNSKeys(root); err != nil {
		return "", err
	}

	if root.Anchor != "" {
		return "", clashMetaDNSInvalid("顶层不要写 & 锚点")
	}
	// 顶层改成块式（去掉流式与显式标签，标签会单独占一行），嵌套的写法保持原样
	root.Style = 0
	root.Tag = ""
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return "", clashMetaDNSInvalid("整理格式失败：" + err.Error())
	}
	if err := enc.Close(); err != nil {
		return "", clashMetaDNSInvalid("整理格式失败：" + err.Error())
	}
	out := strings.TrimRight(buf.String(), "\n")
	// 整理前后的内容必须一样（编码器搬动注释时出过错就会不一样）；转义写法解码后可能出现 {{，查整理后的文本
	if !sameYAMLValue(text, out) {
		return "", clashMetaDNSInvalid("整理格式后内容变了，请去掉注释或简化写法后再保存")
	}
	if strings.Contains(out, "{{") {
		return "", clashMetaDNSInvalid("不能包含 {{ }} 占位写法")
	}
	if len(out) > ClashMetaDNSMaxBytes {
		return "", clashMetaDNSInvalid(fmt.Sprintf("自定义 DNS 段不能超过 %d KB", ClashMetaDNSMaxBytes>>10))
	}
	return out, nil
}

// checkClashMetaDNSKeys 查顶层的键：不许 dns、保留键、重复键，enhanced-mode 取值合法，nameserver 是非空列表。
func checkClashMetaDNSKeys(root *yaml.Node) error {
	seen := map[string]bool{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if k.Kind != yaml.ScalarNode || k.Value == "<<" {
			return clashMetaDNSInvalid("顶层的键要写成普通的名字，如 nameserver")
		}
		key := k.Value
		if key == "dns" {
			return clashMetaDNSInvalid("不要写 dns: 这一行，直接写它下面的键")
		}
		if msg, ok := clashMetaDNSReserved[key]; ok {
			return clashMetaDNSInvalid(msg)
		}
		if seen[key] {
			return clashMetaDNSInvalid("键 " + key + " 重复了")
		}
		seen[key] = true
		switch key {
		case "enhanced-mode":
			if v.Kind != yaml.ScalarNode || !clashMetaEnhancedModes[v.Value] {
				return clashMetaDNSInvalid("enhanced-mode 只能是 redir-host、fake-ip 或 normal")
			}
		case "nameserver", "proxy-server-nameserver":
			if !nonEmptyScalarList(v) {
				return clashMetaDNSInvalid(key + " 要写成非空的地址列表")
			}
		}
	}
	if !seen["nameserver"] {
		return clashMetaDNSInvalid("必须写 nameserver（不写时部分客户端会改用明文的境外 DNS）")
	}
	if !seen["proxy-server-nameserver"] {
		return clashMetaDNSInvalid("必须写 proxy-server-nameserver（节点域名用它解析）")
	}
	return nil
}

func nonEmptyScalarList(v *yaml.Node) bool {
	if v.Kind != yaml.SequenceNode || len(v.Content) == 0 {
		return false
	}
	for _, item := range v.Content {
		if item.Kind != yaml.ScalarNode || item.Value == "" {
			return false
		}
	}
	return true
}

func sameYAMLValue(a, b string) bool {
	var va, vb any
	if yaml.Unmarshal([]byte(a), &va) != nil || yaml.Unmarshal([]byte(b), &vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// clashMetaDNSDigest 是审计里代替原文的摘要（原文最长 16KB，前后两份会超过审计 data 的上限）。
func clashMetaDNSDigest(text string) string {
	if text == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
