package service

// 外部落地的多协议出站（vless / vmess / trojan）：值规则与节点端 pdnd/outbound 的构造校验一致，
// 面板这里先拦，免得存进去的配置下发后被入口节点当坏版本。只做裸 TCP 承载（不收 network / ws / grpc 一类键）。
// 能力门在 chain_external_gate.go（chainExternalAllowed 按类型判断）。

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// FeatureOutboundProto：节点端能把 vless / vmess / trojan 当出站拨出去（与 pdnd `panel/types.go` 同值）。
const FeatureOutboundProto = "outbound_proto_v1"

// chainExternalProtoTypes 是除 chain_external_v1 外还要入口节点报 outbound_proto_v1 才能下发的类型。
var chainExternalProtoTypes = map[string]bool{"vless": true, "vmess": true, "trojan": true}

// chainExternalNeedsProto 报告存库的类型是否要多协议出站能力。
func chainExternalNeedsProto(typ string) bool { return chainExternalProtoTypes[typ] }

var (
	chainExternalUUIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	chainExternalALPNRe = regexp.MustCompile(`^[\x21-\x7e]{1,64}$`)
)

// 与节点端 outbound/utls.go 的指纹表同。
var chainExternalFingerprints = map[string]bool{
	"chrome": true, "firefox": true, "safari": true, "ios": true, "edge": true,
	"360": true, "qq": true, "random": true, "randomized": true,
}

var chainExternalVMessSecurity = map[string]bool{
	"auto": true, "none": true, "zero": true, "aes-128-gcm": true, "chacha20-poly1305": true,
}

// chainExternalALPN 收文本数组或逗号分隔的文本，规范成去空白的数组。
func chainExternalALPN(v any) ([]string, error) {
	var raw []string
	switch t := v.(type) {
	case string:
		raw = strings.Split(t, ",")
	case []any:
		for _, x := range t {
			s, ok := x.(string)
			if !ok {
				return nil, chainExternalErr("外部落地的 alpn 要是文本数组")
			}
			raw = append(raw, s)
		}
	default:
		return nil, chainExternalErr("外部落地的 alpn 要是文本数组")
	}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !chainExternalALPNRe.MatchString(s) {
			return nil, chainExternalErr("外部落地的 alpn 含非法值")
		}
		out = append(out, s)
	}
	if len(out) > 8 {
		return nil, chainExternalErr("外部落地的 alpn 太多")
	}
	return out, nil
}

// chainExternalCheckProto 校验多协议出站的取值（键与类型已按白名单过了一遍，insecure 已拒掉）。
func chainExternalCheckProto(typ string, m map[string]any) error {
	str := func(k string) string { s, _ := m[k].(string); return s }
	_, reality := m["reality_public_key"]
	tlsOn := m["tls"] == true || typ == "trojan" // trojan 本身就跑在 TLS 里

	if id, has := m["uuid"]; has {
		u := strings.ToLower(id.(string))
		if !chainExternalUUIDRe.MatchString(u) {
			return chainExternalErr("外部落地的 uuid 格式不对（要 8-4-4-4-12 的十六进制）")
		}
		m["uuid"] = u
	}
	if _, has := m["reality_short_id"]; has && !reality {
		return chainExternalErr("填了 reality_short_id 却没填 reality_public_key")
	}
	if reality {
		if m["tls"] == true {
			return chainExternalErr("TLS 与 REALITY 只能二选一")
		}
		key, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(str("reality_public_key"), "="))
		if err != nil || len(key) != 32 {
			return chainExternalErr("reality_public_key 要是 32 字节的 base64url 公钥")
		}
		if sid := str("reality_short_id"); sid != "" {
			if b, err := hex.DecodeString(sid); err != nil || len(b) > 8 {
				return chainExternalErr("reality_short_id 要是不超过 16 位、偶数位的十六进制")
			}
			m["reality_short_id"] = strings.ToLower(sid)
		}
		if str("sni") == "" {
			return chainExternalErr("REALITY 要填 sni（伪装站域名）")
		}
	} else if !tlsOn {
		for _, k := range []string{"sni", "alpn", "fingerprint"} {
			if _, has := m[k]; has {
				return chainExternalErr(fmt.Sprintf("没开 TLS 时不能填 %s", k))
			}
		}
	}
	if fp, has := m["fingerprint"]; has {
		f := strings.ToLower(fp.(string))
		if !chainExternalFingerprints[f] {
			return chainExternalErr(fmt.Sprintf("TLS 指纹不支持：%s", f))
		}
		m["fingerprint"] = f
	}

	switch typ {
	case "vless":
		switch str("flow") {
		case "":
		case "xtls-rprx-vision":
			if !tlsOn && !reality {
				return chainExternalErr("flow xtls-rprx-vision 要开 TLS 或 REALITY")
			}
		default:
			return chainExternalErr(fmt.Sprintf("VLESS flow 不支持：%s（只收空或 xtls-rprx-vision）", str("flow")))
		}
	case "vmess":
		if sec, has := m["security"]; has {
			s := strings.ToLower(sec.(string))
			if !chainExternalVMessSecurity[s] {
				return chainExternalErr(fmt.Sprintf("VMess 加密不支持：%s", s))
			}
			m["security"] = s
		}
		if _, has := m["alter_id"]; has {
			return chainExternalErr("VMess alter_id 只支持 0（AEAD）")
		}
	}
	return nil
}
