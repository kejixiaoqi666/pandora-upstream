package service

// 链式组外部落地（迁移 00230）：成员不选自己的落地节点，直接填一个外部出站，入口节点认到这个成员的凭据就经它出去。
// 类型只放节点端（pdnd/outbound 注册表）真能拨出去的，与 routingOutboundTypes 同一前提：
// 放行节点端不认识的类型，面板能存、入口节点却会因「不支持的出站类型」把整份配置当坏版本。
// shadowsocks、socks、http 要入口节点报 chain_external_v1；vless / vmess / trojan 还要报 outbound_proto_v1
// （能力门见 chain_external_gate.go，加成员、下发、订阅同一个判断）。
// settings 只收白名单里的键，键名与节点端 outbound 包一致（平铺：server / server_port / uuid / password / tls / sni / alpn …）。
// 值规则与节点端构造一致（chain_external_contract_test.go 对照）：面板收下的，入口节点必能构造；不收跳过证书校验，
// 地址不收回环、内网、保留 IP 与 localhost（解析后的真实目标由节点端 public_only 再拦一道，见 chain_config.go）。
// 外部落地没有内部链路，也就没有成员用量小时汇总（chain_usage.go 按落地上的链路节点记）；扣量照旧在入口节点按两级倍率记。

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/aegispanel/aegis/internal/pkg/safehttp"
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
}

// chainExternalTypeAlias 是导入时常见的别名。
var chainExternalTypeAlias = map[string]string{"socks5": "socks", "ss": "shadowsocks"}

// chainExternalSSMethods 与节点端 outbound.secureShadowsocksMethods 同表：只收 AEAD 与 2022。
var chainExternalSSMethods = map[string]bool{
	"aes-128-gcm": true, "aes-192-gcm": true, "aes-256-gcm": true,
	"chacha20-ietf-poly1305": true, "xchacha20-ietf-poly1305": true,
	"2022-blake3-aes-128-gcm": true, "2022-blake3-aes-256-gcm": true,
	"2022-blake3-chacha20-poly1305": true,
}

// chainExternalSS2022KeyLen 是 2022 方法每段密钥的字节数（sing-shadowsocks2 按 base64 解出后核长度）。
var chainExternalSS2022KeyLen = map[string]int{
	"2022-blake3-aes-128-gcm": 16, "2022-blake3-aes-256-gcm": 32, "2022-blake3-chacha20-poly1305": 32,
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
		return "", chainExternalErr(fmt.Sprintf("外部落地的类型不支持：%s（入口节点能拨 shadowsocks、socks、http、vless、vmess、trojan）", in.Type))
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
		case "alter_id":
			f, ok := v.(float64)
			if !ok || f != math.Trunc(f) || f < 0 || f > 65535 {
				return "", chainExternalErr("外部落地的 alter_id 要是 0 到 65535 的整数")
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
			b, ok := v.(bool)
			if !ok {
				return "", chainExternalErr(fmt.Sprintf("外部落地的 %s 要是 true 或 false", k))
			}
			if k == "insecure" {
				if b {
					return "", chainExternalErr("外部落地不能跳过证书校验")
				}
				delete(m, k)
				continue
			}
		default:
			s, ok := v.(string)
			if !ok {
				return "", chainExternalErr(fmt.Sprintf("外部落地的 %s 要是文本", k))
			}
			// 节点端读文本一律去首尾空白（outbound.Str）：口令首尾有空白会与节点端不一致，直接拒；全是空白当没填
			if t := strings.TrimSpace(s); k != "password" || t == "" {
				s = t
			} else if t != s {
				return "", chainExternalErr("外部落地的口令首尾不能有空白")
			}
			if utf8.RuneCountInString(s) > chainExternalMaxField || strings.ContainsRune(s, '\x00') {
				return "", chainExternalErr(fmt.Sprintf("外部落地的 %s 太长或含非法字符", k))
			}
			if s == "" {
				if required || k == "reality_public_key" {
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
	if !chainExternalPublicHost(server) {
		return chainExternalErr("外部落地的地址不能是本机、内网或保留地址")
	}
	switch typ {
	case "shadowsocks":
		method := strings.ToLower(m["method"].(string))
		if !chainExternalSSMethods[method] {
			return chainExternalErr(fmt.Sprintf("Shadowsocks 加密方式不支持：%s（只收 AEAD 与 2022 系列）", method))
		}
		m["method"] = method
		if keyLen, ok := chainExternalSS2022KeyLen[method]; ok {
			if err := chainExternalCheckSS2022Key(method, m["password"].(string), keyLen); err != nil {
				return err
			}
		}
	case "http":
		if _, has := m["sni"]; has && m["tls"] != true {
			return chainExternalErr("没开 TLS 时不能填 SNI")
		}
	case "vless", "vmess", "trojan":
		return chainExternalCheckProto(typ, m)
	}
	return nil
}

// chainExternalPublicHost 报告地址是不是可当外部落地的主机：IP 字面量要是公网地址（与 safehttp、pdnd core 同表），
// 域名不收 localhost。域名解析到内网的情况由入口节点拨号时（public_only）拦。
func chainExternalPublicHost(server string) bool {
	host := strings.TrimSuffix(strings.ToLower(server), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if a, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")); err == nil {
		return safehttp.IsPublicAddr(a)
	}
	return true
}

// chainExternalCheckSS2022Key 按节点端（sing-shadowsocks2）的口径核 2022 密钥：冒号分隔的每段都是标准 base64，
// 解出来正好 keyLen 字节；chacha20 版不支持多段（SIP023 身份头只有 AES 版）。
func chainExternalCheckSS2022Key(method, password string, keyLen int) error {
	parts := strings.Split(password, ":")
	if len(parts) > 1 && strings.Contains(method, "chacha20") {
		return chainExternalErr("2022-blake3-chacha20-poly1305 的密钥只能是一段")
	}
	for _, p := range parts {
		if b, err := base64.StdEncoding.DecodeString(p); err != nil || len(b) != keyLen {
			return chainExternalErr(fmt.Sprintf("%s 的密钥要是 %d 字节的 base64（多段用冒号分隔）", method, keyLen))
		}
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
