package v6core

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/aegispanel/nodeagent/core"
)

const (
	routingTabFlag         = "--routing-file"
	routingTabName         = "routing.tab"
	routingMaxSS2022B64Len = 64
	routingMaxSocksCredLen = 255
	routingMaxServerLen    = 253
)

type rawRoutingInput struct {
	outbounds []map[string]any
	routes    []map[string]any
	final     string
}

type normalizedOutbound struct {
	line  string
	creds []string
}

// translateRouting 校验并翻译分流配置（节点同时传 raw 和 typed 时，两者须生成相同的路由表）。
// 非默认直出时将 routing.tab 写入 spec.SecretFiles（--routing-file），并把所有出站凭据及编码形态写入 spec.ExtraSecrets。
func translateRouting(raw map[string]any, routing *core.Routing, spec *TranslatedInbound) error {
	if spec == nil {
		return fmt.Errorf("v6core: nil translated inbound")
	}
	rawIn, err := extractRawRouting(raw)
	if err != nil {
		return err
	}
	if routing != nil && len(routing.RuleSets) > 0 {
		return fmt.Errorf("v6core: rule_sets unsupported")
	}
	typedFinal := ""
	if routing != nil {
		if hasRoutingBadByte(routing.Final, false) {
			return fmt.Errorf("v6core: invalid final outbound")
		}
		typedFinal = strings.TrimSpace(routing.Final)
	}
	rawActive := len(rawIn.outbounds) > 0 || len(rawIn.routes) > 0 || rawIn.final != ""
	typedActive := routing != nil && (len(routing.Outbounds) > 0 || len(routing.Routes) > 0 || typedFinal != "")
	if rawActive && typedActive {
		// node.installConfig 同时传入原始文档和解析结果。比较规范化后的文件，避免遗漏未知字段。
		var fromRaw, fromTyped TranslatedInbound
		if err := translateRouting(raw, nil, &fromRaw); err != nil {
			return err
		}
		if err := translateRouting(nil, routing, &fromTyped); err != nil {
			return err
		}
		if !bytes.Equal(routingContent(&fromRaw), routingContent(&fromTyped)) {
			return fmt.Errorf("v6core: conflicting raw and typed routing")
		}
		spec.SecretFiles = append(spec.SecretFiles, fromTyped.SecretFiles...)
		spec.ExtraSecrets = append(spec.ExtraSecrets, fromTyped.ExtraSecrets...)
		return nil
	}
	if !rawActive && !typedActive {
		return nil
	}
	var tObs []core.Outbound
	var tRts []core.Route
	finalT := typedFinal
	if typedActive {
		tObs, tRts = routing.Outbounds, routing.Routes
	} else {
		if tObs, err = rawToTypedOutbounds(rawIn.outbounds); err != nil {
			return err
		}
		if tRts, err = rawToTypedRoutes(rawIn.routes); err != nil {
			return err
		}
		finalT = rawIn.final
	}
	defined := make(map[string]bool)
	obs := make([]normalizedOutbound, 0, len(tObs))
	for _, ob := range tObs {
		item, err := translateOneOutbound(ob.Tag, ob.Type, ob.Settings, defined)
		if err != nil {
			return err
		}
		obs = append(obs, item)
	}
	rts := make([]string, 0, len(tRts))
	for _, rt := range tRts {
		if rt.Audit != 0 {
			return fmt.Errorf("v6core: route audit unsupported")
		}
		line, err := translateOneRoute(rt.OutboundTag, rt.Matcher, defined)
		if err != nil {
			return err
		}
		rts = append(rts, line)
	}
	if finalT == "" {
		finalT = "direct"
	} else if !isValidRoutingIdent(finalT) {
		return fmt.Errorf("v6core: invalid final outbound")
	} else if finalT != "direct" && finalT != "block" && !defined[finalT] {
		return fmt.Errorf("v6core: unknown final outbound %q", finalT)
	}
	// 仅默认 direct 且无自定义出站/规则时不生成路由文件，保持与纯直出节点一致。
	if len(obs) == 0 && len(rts) == 0 && finalT == "direct" {
		return nil
	}
	for _, sf := range spec.SecretFiles {
		if sf.Flag == routingTabFlag || sf.Name == routingTabName {
			return fmt.Errorf("v6core: duplicate routing file")
		}
	}
	var b strings.Builder
	b.WriteString("version\t1\n")
	for _, ob := range obs {
		b.WriteString(ob.line + "\n")
		spec.ExtraSecrets = appendUniqueSecrets(spec.ExtraSecrets, ob.creds...)
	}
	for _, line := range rts {
		b.WriteString(line + "\n")
	}
	b.WriteString("final\t" + finalT + "\n")
	spec.SecretFiles = append(spec.SecretFiles, SecretFile{Flag: routingTabFlag, Name: routingTabName, Content: []byte(b.String())})
	return nil
}

func extractRawRouting(raw map[string]any) (rawRoutingInput, error) {
	var out rawRoutingInput
	if raw == nil {
		return out, nil
	}
	if s, present, err := rawStringStrict(raw, "final"); err != nil {
		return out, err
	} else if present {
		trimmed := strings.TrimSpace(s)
		if hasRoutingBadByte(s, false) || (trimmed != "" && !isValidRoutingIdent(trimmed)) {
			return out, fmt.Errorf("v6core: invalid final outbound")
		}
		out.final = trimmed
	}
	if err := rejectRawRuleSets(raw); err != nil {
		return out, err
	}
	for _, field := range []string{"outbounds", "routes"} {
		v, ok := raw[field]
		if !ok {
			continue
		}
		items, err := rawObjectSliceStrict(v, field)
		if err != nil {
			return out, err
		}
		if field == "outbounds" {
			out.outbounds = items
		} else {
			out.routes = items
		}
	}
	return out, nil
}

func rejectRawRuleSets(raw map[string]any) error {
	v, ok := raw["rule_sets"]
	if !ok {
		return nil
	}
	var isNil bool
	var n int
	switch x := v.(type) {
	case []any:
		isNil, n = x == nil, len(x)
	case []string:
		isNil, n = x == nil, len(x)
	case []map[string]any:
		isNil, n = x == nil, len(x)
	case map[string]any:
		isNil, n = x == nil, len(x)
	case map[string]string:
		isNil, n = x == nil, len(x)
	default:
		return fmt.Errorf("v6core: rule_sets must be an empty array or object")
	}
	if isNil {
		return fmt.Errorf("v6core: rule_sets must be an empty array or object")
	}
	if n > 0 {
		return fmt.Errorf("v6core: rule_sets unsupported")
	}
	return nil
}

func rawObjectSliceStrict(v any, field string) ([]map[string]any, error) {
	switch x := v.(type) {
	case []any:
		if x == nil {
			break
		}
		out := make([]map[string]any, len(x))
		for i, item := range x {
			m, ok := item.(map[string]any)
			if !ok || m == nil {
				return nil, fmt.Errorf("v6core: %s[%d] must be an object", field, i)
			}
			out[i] = m
		}
		return out, nil
	case []string:
		if x != nil && len(x) == 0 {
			return nil, nil
		}
	case []map[string]any:
		if x == nil {
			break
		}
		for i, m := range x {
			if m == nil {
				return nil, fmt.Errorf("v6core: %s[%d] must be an object", field, i)
			}
		}
		return x, nil
	}
	return nil, fmt.Errorf("v6core: %s must be an empty array or an array of objects", field)
}

func rawToTypedOutbounds(items []map[string]any) ([]core.Outbound, error) {
	out := make([]core.Outbound, 0, len(items))
	for _, ob := range items {
		tag, ok, err := rawStringStrict(ob, "tag")
		if err != nil || !ok {
			return nil, fmt.Errorf("v6core: outbound tag is required")
		}
		typ, ok, err := rawStringStrict(ob, "type")
		if err != nil || !ok {
			return nil, fmt.Errorf("v6core: outbound type is required")
		}
		var settings map[string]any
		if sv, exists := ob["settings"]; exists {
			sm, isMap := sv.(map[string]any)
			if !isMap || sm == nil {
				return nil, fmt.Errorf("v6core: outbound settings must be an object")
			}
			settings = sm
		}
		// 合并顶层扩展字段与 settings，拒绝两处同名不同值的参数混淆。
		merged := make(map[string]any, len(ob)+len(settings))
		for k, v := range settings {
			merged[k] = v
		}
		for k, v := range ob {
			if k == "tag" || k == "type" || k == "settings" {
				continue
			}
			if prev, dup := merged[k]; dup && !routingValuesEqual(prev, v) {
				return nil, fmt.Errorf("v6core: outbound field %q conflicts with settings", k)
			}
			merged[k] = v
		}
		out = append(out, core.Outbound{Tag: tag, Type: typ, Settings: merged})
	}
	return out, nil
}

func rawToTypedRoutes(items []map[string]any) ([]core.Route, error) {
	out := make([]core.Route, 0, len(items))
	for _, rt := range items {
		for k := range rt {
			if k != "outbound" && k != "matcher" && k != "audit" {
				return nil, fmt.Errorf("v6core: unsupported route field %q", k)
			}
		}
		audit, present, err := rawIntStrict(rt, "audit")
		if err != nil {
			return nil, err
		}
		if present && audit != 0 {
			return nil, fmt.Errorf("v6core: route audit unsupported")
		}
		target, ok, err := rawStringStrict(rt, "outbound")
		if err != nil || !ok {
			return nil, fmt.Errorf("v6core: route outbound is required")
		}
		var matcher map[string]any
		if mv, exists := rt["matcher"]; exists {
			m, isMap := mv.(map[string]any)
			if !isMap || m == nil {
				return nil, fmt.Errorf("v6core: route matcher must be an object")
			}
			matcher = m
		}
		out = append(out, core.Route{OutboundTag: target, Matcher: matcher, Audit: int64(audit)})
	}
	return out, nil
}

func routingValuesEqual(a, b any) bool {
	if sa, ok := a.(string); ok {
		sb, ok := b.(string)
		return ok && sa == sb
	}
	if ba, ok := a.(bool); ok {
		bb, ok := b.(bool)
		return ok && ba == bb
	}
	ia, _, ea := rawIntStrict(map[string]any{"v": a}, "v")
	ib, _, eb := rawIntStrict(map[string]any{"v": b}, "v")
	return ea == nil && eb == nil && ia == ib
}

var (
	allowedDirectFields   = map[string]bool{"domain_strategy": true, "send_through": true}
	allowedBlockFields    = map[string]bool{}
	allowedSocksFields    = map[string]bool{"server": true, "server_port": true, "username": true, "password": true, "send_through": true}
	allowedHTTPFields     = map[string]bool{"server": true, "server_port": true, "username": true, "password": true, "send_through": true, "tls": true}
	allowedSSFields       = map[string]bool{"server": true, "server_port": true, "method": true, "cipher": true, "password": true, "plugin": true, "tls": true}
	outboundAllowedByType = map[string]map[string]bool{
		"direct": allowedDirectFields, "block": allowedBlockFields,
		"socks": allowedSocksFields, "socks5": allowedSocksFields,
		"http": allowedHTTPFields, "shadowsocks": allowedSSFields, "ss": allowedSSFields,
	}
)

func translateOneOutbound(tagRaw, typRaw string, fields map[string]any, defined map[string]bool) (normalizedOutbound, error) {
	tag := strings.TrimSpace(tagRaw)
	if hasRoutingBadByte(tagRaw, false) || !isValidRoutingIdent(tag) {
		return normalizedOutbound{}, fmt.Errorf("v6core: invalid outbound tag")
	}
	if low := strings.ToLower(tag); low == "direct" || low == "block" {
		return normalizedOutbound{}, fmt.Errorf("v6core: reserved outbound tag %q", tag)
	}
	if defined[tag] {
		return normalizedOutbound{}, fmt.Errorf("v6core: duplicate outbound tag %q", tag)
	}
	if hasRoutingBadByte(typRaw, false) {
		return normalizedOutbound{}, fmt.Errorf("v6core: invalid outbound type")
	}
	typ := strings.ToLower(strings.TrimSpace(typRaw))
	allowed, ok := outboundAllowedByType[typ]
	if !ok {
		return normalizedOutbound{}, fmt.Errorf("v6core: unsupported outbound type %q", typ)
	}
	for k := range fields {
		if !allowed[k] {
			return normalizedOutbound{}, fmt.Errorf("v6core: unsupported outbound field %q", k)
		}
	}

	var res normalizedOutbound
	var err error
	switch typ {
	case "direct":
		res.line, err = buildDirectOutboundLine(tag, fields)
	case "block":
		res.line = "outbound\t" + tag + "\tblock"
	case "socks", "socks5":
		res.line, res.creds, err = buildRelayOutboundLine(tag, "socks5", fields, false)
	case "http":
		res.line, res.creds, err = buildRelayOutboundLine(tag, "http", fields, true)
	case "shadowsocks", "ss":
		res.line, res.creds, err = buildSSOutboundLine(tag, fields)
	}
	if err != nil {
		return normalizedOutbound{}, err
	}
	defined[tag] = true
	return res, nil
}

func buildDirectOutboundLine(tag string, fields map[string]any) (string, error) {
	line := "outbound\t" + tag + "\tdirect"
	if dsRaw, present, err := rawStringStrict(fields, "domain_strategy"); err != nil {
		return "", err
	} else if present {
		if hasRoutingBadByte(dsRaw, false) {
			return "", fmt.Errorf("v6core: invalid direct domain_strategy")
		}
		switch ds := strings.ToLower(strings.TrimSpace(dsRaw)); ds {
		case "":
		case "prefer_ipv4", "prefer_ipv6", "ipv4_only", "ipv6_only":
			line += "\tdomain_strategy=" + ds
		default:
			return "", fmt.Errorf("v6core: unsupported direct domain_strategy")
		}
	}
	if st, err := parseRoutingSendThrough(fields); err != nil {
		return "", err
	} else if st != "" {
		line += "\tsend_through=" + st
	}
	return line, nil
}

func buildRelayOutboundLine(tag, normType string, fields map[string]any, isHTTP bool) (string, []string, error) {
	explicitTLSFalse := false
	if isHTTP {
		if tlsVal, present, err := rawBoolStrict(fields, "tls"); err != nil {
			return "", nil, err
		} else if present {
			if tlsVal {
				return "", nil, fmt.Errorf("v6core: unsupported http outbound tls")
			}
			explicitTLSFalse = true
		}
	}
	server, port, err := parseRoutingServerAndPort(fields)
	if err != nil {
		return "", nil, err
	}
	user, _, err := rawStringStrict(fields, "username")
	if err != nil || hasRoutingBadByte(user, false) {
		return "", nil, fmt.Errorf("v6core: invalid outbound username")
	}
	pass, _, err := rawStringStrict(fields, "password")
	if err != nil || hasRoutingBadByte(pass, false) {
		return "", nil, fmt.Errorf("v6core: invalid outbound password")
	}
	if (user == "") != (pass == "") {
		return "", nil, fmt.Errorf("v6core: incomplete outbound credentials")
	}
	if normType == "socks5" && (len(user) > routingMaxSocksCredLen || len(pass) > routingMaxSocksCredLen) {
		return "", nil, fmt.Errorf("v6core: socks5 credential exceeds 255 bytes")
	}
	// RFC 7617 Basic 认证中 user-id 不允许冒号，避免与 password 分隔符混淆。
	if isHTTP && strings.ContainsRune(user, ':') {
		return "", nil, fmt.Errorf("v6core: invalid http outbound username")
	}
	st, err := parseRoutingSendThrough(fields)
	if err != nil {
		return "", nil, err
	}
	line := fmt.Sprintf("outbound\t%s\t%s\tserver=%s\tserver_port=%d", tag, normType, server, port)
	if user != "" {
		line += "\tusername=" + user
	}
	if pass != "" {
		line += "\tpassword=" + pass
	}
	if explicitTLSFalse {
		line += "\ttls=false"
	}
	if st != "" {
		line += "\tsend_through=" + st
	}
	return line, collectRelaySecrets(user, pass), nil
}

func buildSSOutboundLine(tag string, fields map[string]any) (string, []string, error) {
	if plugin, present, err := rawStringStrict(fields, "plugin"); err != nil || (present && strings.TrimSpace(plugin) != "") {
		return "", nil, fmt.Errorf("v6core: unsupported shadowsocks outbound plugin")
	}
	if tlsVal, present, err := rawBoolStrict(fields, "tls"); err != nil || (present && tlsVal) {
		return "", nil, fmt.Errorf("v6core: unsupported shadowsocks outbound tls")
	}
	server, port, err := parseRoutingServerAndPort(fields)
	if err != nil {
		return "", nil, err
	}
	methodRaw, _, e1 := rawStringStrict(fields, "method")
	cipherRaw, _, e2 := rawStringStrict(fields, "cipher")
	if e1 != nil || e2 != nil || hasRoutingBadByte(methodRaw, false) || hasRoutingBadByte(cipherRaw, false) {
		return "", nil, fmt.Errorf("v6core: invalid shadowsocks outbound method")
	}
	m, c := strings.ToLower(strings.TrimSpace(methodRaw)), strings.ToLower(strings.TrimSpace(cipherRaw))
	if m != "" && c != "" && m != c {
		return "", nil, fmt.Errorf("v6core: shadowsocks method conflicts with cipher")
	}
	if m == "" {
		m = c
	}
	pass, present, err := rawStringStrict(fields, "password")
	if err != nil || !present || pass == "" || hasRoutingBadByte(pass, false) {
		return "", nil, fmt.Errorf("v6core: invalid shadowsocks outbound password")
	}

	var creds []string
	switch m {
	case "aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305", "xchacha20-ietf-poly1305":
		pb := []byte(pass)
		creds = appendUniqueSecrets(nil, pass, url.QueryEscape(pass), url.PathEscape(pass),
			base64.StdEncoding.EncodeToString(pb), base64.RawStdEncoding.EncodeToString(pb),
			base64.URLEncoding.EncodeToString(pb), base64.RawURLEncoding.EncodeToString(pb))
	case "2022-blake3-aes-128-gcm":
		creds, err = validateSS2022Secrets(pass, 16, true)
	case "2022-blake3-aes-256-gcm":
		creds, err = validateSS2022Secrets(pass, 32, true)
	case "2022-blake3-chacha20-poly1305":
		creds, err = validateSS2022Secrets(pass, 32, false)
	default:
		return "", nil, fmt.Errorf("v6core: unsupported shadowsocks outbound method")
	}
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("outbound\t%s\tshadowsocks\tserver=%s\tserver_port=%d\tmethod=%s\tpassword=%s", tag, server, port, m, pass), creds, nil
}

func parseRoutingServerAndPort(fields map[string]any) (string, int, error) {
	srvRaw, present, err := rawStringStrict(fields, "server")
	if err != nil || !present || hasRoutingBadByte(srvRaw, false) {
		return "", 0, fmt.Errorf("v6core: invalid outbound server")
	}
	srv := strings.TrimSpace(srvRaw)
	if srv == "" || len(srv) > routingMaxServerLen || hasRoutingBadByte(srv, true) || strings.ContainsAny(srv, "/\\@?#=[]") {
		return "", 0, fmt.Errorf("v6core: invalid outbound server")
	}
	port, present, err := rawIntStrict(fields, "server_port")
	if err != nil || !present || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("v6core: invalid outbound server_port")
	}
	return srv, port, nil
}

func parseRoutingSendThrough(fields map[string]any) (string, error) {
	raw, present, err := rawStringStrict(fields, "send_through")
	if err != nil || !present {
		return "", err
	}
	if hasRoutingBadByte(raw, false) {
		return "", fmt.Errorf("v6core: invalid send_through")
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if hasRoutingBadByte(s, true) || strings.ContainsAny(s, "%[]") {
		return "", fmt.Errorf("v6core: invalid send_through")
	}
	addr, err := netip.ParseAddr(s)
	if err != nil || addr.Zone() != "" {
		return "", fmt.Errorf("v6core: invalid send_through")
	}
	if addr = addr.Unmap(); addr.IsUnspecified() || addr.IsMulticast() {
		return "", fmt.Errorf("v6core: invalid send_through")
	}
	return addr.String(), nil
}

func validateSS2022Secrets(pass string, wantLen int, allowMulti bool) ([]string, error) {
	if hasRoutingBadByte(pass, true) {
		return nil, fmt.Errorf("v6core: invalid shadowsocks outbound key")
	}
	parts := []string{pass}
	if strings.ContainsRune(pass, ':') {
		if parts = strings.Split(pass, ":"); !allowMulti || len(parts) != 2 {
			return nil, fmt.Errorf("v6core: invalid shadowsocks outbound key")
		}
	}
	secrets := appendUniqueSecrets(nil, pass, url.QueryEscape(pass), url.PathEscape(pass),
		base64.StdEncoding.EncodeToString([]byte(pass)), base64.RawStdEncoding.EncodeToString([]byte(pass)))
	for _, part := range parts {
		if part == "" || len(part) > routingMaxSS2022B64Len {
			return nil, fmt.Errorf("v6core: invalid shadowsocks outbound key")
		}
		// 严格标准 Base64 解码，与内核 decode_base64_bounded（4 的倍数与严格填充）一致。
		rawBytes, err := base64.StdEncoding.Strict().DecodeString(part)
		if err != nil || len(rawBytes) != wantLen {
			return nil, fmt.Errorf("v6core: invalid shadowsocks outbound key")
		}
		h := hex.EncodeToString(rawBytes)
		secrets = appendUniqueSecrets(secrets, part,
			base64.StdEncoding.EncodeToString(rawBytes), base64.RawStdEncoding.EncodeToString(rawBytes),
			base64.URLEncoding.EncodeToString(rawBytes), base64.RawURLEncoding.EncodeToString(rawBytes),
			url.QueryEscape(part), url.PathEscape(part), h, strings.ToUpper(h))
	}
	return secrets, nil
}

func collectRelaySecrets(user, pass string) []string {
	if user == "" && pass == "" {
		return nil
	}
	var secrets []string
	if user != "" {
		secrets = appendUniqueSecrets(secrets, user, url.QueryEscape(user), url.PathEscape(user))
	}
	if pass != "" {
		pb := []byte(pass)
		secrets = appendUniqueSecrets(secrets, pass, url.QueryEscape(pass), url.PathEscape(pass),
			base64.StdEncoding.EncodeToString(pb), base64.RawStdEncoding.EncodeToString(pb))
	}
	pair := user + ":" + pass
	bStd, bRaw := base64.StdEncoding.EncodeToString([]byte(pair)), base64.RawStdEncoding.EncodeToString([]byte(pair))
	return appendUniqueSecrets(secrets, pair, bStd, bRaw, "Basic "+bStd, "Basic "+bRaw)
}

func isValidRoutingIdent(s string) bool {
	return s != "" && s[0] != '#' && !hasRoutingBadByte(s, true) && !strings.ContainsAny(s, ",=")
}

func hasRoutingBadByte(s string, rejectSpace bool) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == 0x7f || (rejectSpace && c == ' ') {
			return true
		}
	}
	return false
}

func appendUniqueSecrets(dst []string, items ...string) []string {
	for _, s := range items {
		if s != "" && !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	return dst
}
