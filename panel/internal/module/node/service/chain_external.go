package service

// 链式组外部落地（迁移 00230）：成员不选自己的落地节点，直接填一个外部出站，入口节点认到这个成员的凭据就经它出去。
// 类型只放节点端（pdnd/outbound 注册表）真能拨出去的，与 routingOutboundTypes 同一前提：
// 放行节点端不认识的类型，面板能存、入口节点却会因「不支持的出站类型」把整份配置当坏版本。
// shadowsocks、socks、http 各版本节点端都有；vless / vmess / trojan / anytls / hysteria2 / tuic 要入口节点报了
// outbound_proto_v1（chain_external_proto.go）：加成员时拦，下发时再兜一层（不支持的服务器跳过该成员并记原因）。
// settings 只收白名单里的键，键名与节点端 outbound 包一致（平铺：server / server_port / uuid / password / tls / sni / alpn …）。
// 外部落地没有内部链路，也就没有成员用量小时汇总（chain_usage.go 按落地上的链路节点记）；扣量照旧在入口节点按两级倍率记。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// ChainExternal 是外部落地的出站：类型与 settings（口径同 node_outbounds）。
type ChainExternal struct {
	Type     string
	Settings json.RawMessage
}

const (
	chainExternalMaxBytes = 4096
	chainExternalMaxField = 512
)

// chainExternalKeys 是每种类型 settings 允许的键；true = 必填。
var chainExternalKeys = map[string]map[string]bool{
	"shadowsocks": {"server": true, "server_port": true, "method": true, "password": true},
	"socks":       {"server": true, "server_port": true, "username": false, "password": false},
	"http": {"server": true, "server_port": true, "username": false, "password": false,
		"tls": false, "sni": false, "insecure": false},
	"vless": {"server": true, "server_port": true, "uuid": true, "flow": false, "tls": false, "sni": false,
		"alpn": false, "insecure": false, "fingerprint": false, "reality_public_key": false, "reality_short_id": false},
	"vmess": {"server": true, "server_port": true, "uuid": true, "security": false, "alter_id": false,
		"tls": false, "sni": false, "alpn": false, "insecure": false, "fingerprint": false},
	"trojan": {"server": true, "server_port": true, "password": true, "sni": false, "alpn": false,
		"insecure": false, "fingerprint": false, "reality_public_key": false, "reality_short_id": false},
	"anytls": {"server": true, "server_port": true, "password": true, "sni": false, "alpn": false,
		"insecure": false, "fingerprint": false},
	"hysteria2": {"server": true, "server_port": true, "password": true, "obfs_password": false, "sni": false,
		"alpn": false, "insecure": false, "up_mbps": false, "down_mbps": false},
	"tuic": {"server": true, "server_port": true, "uuid": true, "password": false, "sni": false, "alpn": false,
		"insecure": false, "congestion_control": false, "udp_relay_mode": false},
}

// chainExternalTypeAlias 是导入时常见的别名。
var chainExternalTypeAlias = map[string]string{"socks5": "socks", "ss": "shadowsocks", "hy2": "hysteria2"}

// chainExternalSSMethods 与节点端 outbound.secureShadowsocksMethods 同表：只收 AEAD 与 2022。
var chainExternalSSMethods = map[string]bool{
	"aes-128-gcm": true, "aes-192-gcm": true, "aes-256-gcm": true,
	"chacha20-ietf-poly1305": true, "xchacha20-ietf-poly1305": true,
	"2022-blake3-aes-128-gcm": true, "2022-blake3-aes-256-gcm": true,
	"2022-blake3-chacha20-poly1305": true, "2022-blake3-chacha8-poly1305": true,
}

func chainExternalErr(msg string) error { return inventoryInvalid("external", msg) }

// validateChainExternal 校验外部出站并规范成存库的 JSON 文本（{"type","settings"}，settings 只留白名单键）。
func validateChainExternal(in ChainExternal) (string, error) {
	typ := strings.ToLower(strings.TrimSpace(in.Type))
	if a, ok := chainExternalTypeAlias[typ]; ok {
		typ = a
	}
	keys, ok := chainExternalKeys[typ]
	if !ok {
		return "", chainExternalErr(fmt.Sprintf("外部落地的类型不支持：%s（入口节点能拨 shadowsocks、socks、http、vless、vmess、trojan、anytls、hysteria2、tuic）", in.Type))
	}
	if len(in.Settings) > chainExternalMaxBytes {
		return "", chainExternalErr("外部落地的配置太长")
	}
	if bytes.Contains(in.Settings, []byte(`\u0000`)) {
		return "", chainExternalErr("外部落地的配置不能含空字符")
	}
	var m map[string]any
	if err := json.Unmarshal(in.Settings, &m); err != nil || m == nil {
		return "", chainExternalErr("外部落地的 settings 必须是 JSON 对象")
	}
	for k := range m {
		if _, ok := keys[k]; !ok {
			return "", chainExternalErr(fmt.Sprintf("外部落地（%s）不认识的配置项：%s", typ, k))
		}
	}
	for k, required := range keys {
		v, present := m[k]
		if !present || v == nil {
			if required {
				return "", chainExternalErr(fmt.Sprintf("外部落地缺少 %s", k))
			}
			delete(m, k)
			continue
		}
		switch k {
		case "server_port":
			f, ok := v.(float64)
			if !ok || f != math.Trunc(f) || f < 1 || f > 65535 {
				return "", chainExternalErr("外部落地的端口要在 1 到 65535 之间")
			}
			m[k] = int(f)
		case "alter_id", "up_mbps", "down_mbps":
			f, ok := v.(float64)
			if !ok || f != math.Trunc(f) || f < 0 || f > 100000 {
				return "", chainExternalErr(fmt.Sprintf("外部落地的 %s 要是 0 到 100000 的整数", k))
			}
			if f == 0 {
				delete(m, k)
				continue
			}
			m[k] = int(f)
		case "alpn":
			list, err := chainExternalALPN(v)
			if err != nil {
				return "", err
			}
			if len(list) == 0 {
				delete(m, k)
				continue
			}
			m[k] = list
		case "tls", "insecure":
			if _, ok := v.(bool); !ok {
				return "", chainExternalErr(fmt.Sprintf("外部落地的 %s 要是 true 或 false", k))
			}
		default:
			s, ok := v.(string)
			if !ok {
				return "", chainExternalErr(fmt.Sprintf("外部落地的 %s 要是文本", k))
			}
			if k != "password" && k != "obfs_password" {
				s = strings.TrimSpace(s)
			}
			if utf8.RuneCountInString(s) > chainExternalMaxField || strings.ContainsRune(s, '\x00') {
				return "", chainExternalErr(fmt.Sprintf("外部落地的 %s 太长或含非法字符", k))
			}
			if s == "" {
				if required {
					return "", chainExternalErr(fmt.Sprintf("外部落地缺少 %s", k))
				}
				delete(m, k)
				continue
			}
			m[k] = s
		}
	}
	if err := chainExternalCheckValues(typ, m); err != nil {
		return "", err
	}
	out, err := json.Marshal(map[string]any{"type": typ, "settings": m})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func chainExternalCheckValues(typ string, m map[string]any) error {
	server, _ := m["server"].(string)
	if strings.ContainsAny(server, " \t/\\?#@") || len(server) > 253 {
		return chainExternalErr("外部落地的地址要是域名或 IP")
	}
	switch typ {
	case "shadowsocks":
		method := strings.ToLower(m["method"].(string))
		if !chainExternalSSMethods[method] {
			return chainExternalErr(fmt.Sprintf("Shadowsocks 加密方式不支持：%s（只收 AEAD 与 2022 系列）", method))
		}
		m["method"] = method
	case "http":
		if _, has := m["sni"]; has && m["tls"] != true {
			return chainExternalErr("没开 TLS 时不能填 SNI")
		}
		if _, has := m["insecure"]; has && m["tls"] != true {
			return chainExternalErr("没开 TLS 时不能设跳过证书校验")
		}
	default:
		return chainExternalCheckProto(typ, m)
	}
	return nil
}

// parseChainExternal 把库里的 JSON 文本读回结构；坏数据返回 nil（迁移的 CHECK 只保证是对象）。
func parseChainExternal(raw *string) *ChainExternal {
	if raw == nil || *raw == "" {
		return nil
	}
	var v struct {
		Type     string          `json:"type"`
		Settings json.RawMessage `json:"settings"`
	}
	if json.Unmarshal([]byte(*raw), &v) != nil || v.Type == "" {
		return nil
	}
	return &ChainExternal{Type: v.Type, Settings: v.Settings}
}

// chainExternalAudit 是审计里记的外部落地摘要：类型与地址端口，不记口令。
func chainExternalAudit(raw *string) map[string]any {
	ext := parseChainExternal(raw)
	if ext == nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(ext.Settings, &m)
	return map[string]any{"type": ext.Type, "server": m["server"], "server_port": m["server_port"]}
}
