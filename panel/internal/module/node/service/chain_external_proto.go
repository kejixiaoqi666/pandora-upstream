package service

// 外部落地的多协议出站（vless / vmess / trojan / anytls / hysteria2 / tuic）：值规则与节点端 pdnd/outbound 的构造校验一致，
// 面板这里先拦，免得存进去的配置下发后被入口节点当坏版本。只做裸 TCP 承载（不收 network / ws / grpc 一类键）。

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// FeatureOutboundProto：节点端能把 vless / vmess / trojan / anytls / hysteria2 / tuic 当出站拨出去（与 pdnd `panel/types.go` 同值）。
const FeatureOutboundProto = "outbound_proto_v1"

// chainExternalProtoUnsupportedMsg 是入口节点所在服务器不支持多协议出站时给后台看的原因。
const chainExternalProtoUnsupportedMsg = "入口节点的节点端版本不支持这种外部落地协议（vless / vmess / trojan / anytls / hysteria2 / tuic），先把这台服务器上所有在线机器升级"

// chainExternalProtoTypes 是要入口节点报 outbound_proto_v1 才能下发的类型。
var chainExternalProtoTypes = map[string]bool{
	"vless": true, "vmess": true, "trojan": true, "anytls": true, "hysteria2": true, "tuic": true,
}

// chainExternalNeedsProto 报告存库的类型是否要多协议出站能力。
func chainExternalNeedsProto(typ string) bool { return chainExternalProtoTypes[typ] }

// chainExternalNeedsProtoRaw 读存库的 JSON 文本判断；坏数据或旧三种都返回 false。
func chainExternalNeedsProtoRaw(raw *string) bool {
	ext := parseChainExternal(raw)
	return ext != nil && chainExternalNeedsProto(ext.Type)
}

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

// chainExternalCheckProto 校验多协议出站的取值（键与类型已按白名单过了一遍）。
func chainExternalCheckProto(typ string, m map[string]any) error {
	str := func(k string) string { s, _ := m[k].(string); return s }
	_, hasPK := m["reality_public_key"]
	reality := hasPK
	tlsOn := m["tls"] == true
	switch typ {
	case "trojan", "anytls", "hysteria2", "tuic":
		tlsOn = true // 这几种协议本身就跑在 TLS 里
	}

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
		if _, has := m["insecure"]; has {
			return chainExternalErr("REALITY 不用设跳过证书校验")
		}
	} else if !tlsOn {
		for _, k := range []string{"sni", "alpn", "insecure", "fingerprint"} {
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
	case "tuic":
		if cc, has := m["congestion_control"]; has {
			c := strings.ToLower(cc.(string))
			if c != "cubic" && c != "new_reno" && c != "bbr" {
				return chainExternalErr(fmt.Sprintf("TUIC 拥塞控制不支持：%s（cubic / new_reno / bbr）", c))
			}
			m["congestion_control"] = c
		}
		if mode, has := m["udp_relay_mode"]; has {
			u := strings.ToLower(mode.(string))
			if u != "native" && u != "quic" {
				return chainExternalErr(fmt.Sprintf("TUIC UDP 转发方式不支持：%s（native / quic）", u))
			}
			m["udp_relay_mode"] = u
		}
	}
	return nil
}

// checkChainExternalGate：外部落地要多协议出站能力时，入口节点所在服务器必须报了 outbound_proto_v1。
// 入口节点没绑服务器时照旧放行（下发时没有服务器可下，chain_config.go 那层也会兜住）。
func (s *Service) checkChainExternalGate(ctx context.Context, entryNodeID uuid.UUID, external *string) error {
	if !chainExternalNeedsProtoRaw(external) {
		return nil
	}
	entry, found, err := s.repo.NodeByID(ctx, entryNodeID, false)
	if err != nil {
		return err
	}
	if !found || entry.ServerID == nil {
		return nil
	}
	if !s.featureSupported(*entry.ServerID, FeatureOutboundProto) {
		return chainExternalErr(chainExternalProtoUnsupportedMsg)
	}
	return nil
}

// chainExternalSkipNote 是入口节点端太旧、外部落地没下发时给后台看的原因（chain_config.go 下发时同一句）。
func chainExternalSkipNote(codes []string) string {
	return fmt.Sprintf("外部落地（编号 %s）没下发：%s", strings.Join(codes, "、"), chainExternalProtoUnsupportedMsg)
}

// fillChainExternalNotes 给有多协议外部落地、入口服务器在线却没报 outbound_proto_v1 的组填原因。
// 不拼整份配置（开了路由的组随后由 fillChainRouteNotes 按真实下发结果覆盖，原因里同样含这一句）；服务器离线时不填。
func (s *Service) fillChainExternalNotes(ctx context.Context, groups []ChainGroup) error {
	var entries []uuid.UUID
	for _, g := range groups {
		if len(chainExternalProtoCodes(g)) > 0 {
			entries = append(entries, g.EntryNodeID)
		}
	}
	if len(entries) == 0 || s.sessions == nil {
		return nil
	}
	servers, err := s.repo.EntryServerIDs(ctx, entries)
	if err != nil {
		return err
	}
	for i := range groups {
		g := &groups[i]
		codes := chainExternalProtoCodes(*g)
		sid, ok := servers[g.EntryNodeID]
		if len(codes) == 0 || !ok || len(s.sessions.TransportFacts(sid)) == 0 {
			continue
		}
		if !s.featureSupported(sid, FeatureOutboundProto) {
			g.RouteNote = chainExternalSkipNote(codes)
		}
	}
	return nil
}

// chainExternalProtoCodes 是组里开着的多协议外部落地的编号。
func chainExternalProtoCodes(g ChainGroup) []string {
	var codes []string
	for _, m := range g.Members {
		if m.Enabled && m.External != nil && chainExternalNeedsProto(m.External.Type) {
			codes = append(codes, strconv.Itoa(m.Code))
		}
	}
	return codes
}
