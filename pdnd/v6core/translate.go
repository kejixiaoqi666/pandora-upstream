package v6core

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/aegispanel/nodeagent/core"
)

var commonKeys = map[string]bool{
	"server_port": true, "listen_ip": true, "protocol": true, "server_name": true,
	"allow_insecure": true, "fingerprint": true, "public_key": true, "candidate_ips": true,
	"cert_mode": true, "cert_path": true, "key_path": true, "cert_pem": true, "key_pem": true,
	"cert_identifier": true, "cert_challenge": true, "dns_provider": true, "dns_env": true,
	"speed_limit_kbps": true, "bandwidth_limit_mbps": true, "final": true,
	"outbounds": true, "routes": true, "rule_sets": true,
}

func forbiddenMetadata(raw map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := raw[k]; ok {
			return true
		}
	}
	return false
}
func rejectUnknown(raw map[string]any, allowed map[string]bool) error {
	for k := range raw {
		if !allowed[k] && !commonKeys[k] {
			return fmt.Errorf("v6core: unsupported field %q", k)
		}
	}
	return nil
}
func validateCommonRaw(raw map[string]any) error {
	for _, key := range []string{"speed_limit_kbps", "bandwidth_limit_mbps"} {
		value, present, err := rawIntStrict(raw, key)
		if err != nil {
			return err
		}
		if present && value != 0 {
			return fmt.Errorf("v6core: %s unsupported", key)
		}
	}
	if value, ok := raw["final"]; ok {
		s, isString := value.(string)
		if !isString || (strings.TrimSpace(s) != "" && strings.TrimSpace(s) != "direct") {
			return fmt.Errorf("v6core: routing final must be direct")
		}
	}
	for _, key := range []string{"outbounds", "routes", "rule_sets"} {
		value, ok := raw[key]
		if !ok || value == nil {
			continue
		}
		switch x := value.(type) {
		case []any:
			if len(x) != 0 {
				return fmt.Errorf("v6core: %s unsupported", key)
			}
		case []string:
			if len(x) != 0 {
				return fmt.Errorf("v6core: %s unsupported", key)
			}
		case []map[string]any:
			if len(x) != 0 {
				return fmt.Errorf("v6core: %s unsupported", key)
			}
		default:
			return fmt.Errorf("v6core: %s must be an empty array", key)
		}
	}
	return nil
}
func listenAddress(cfg *core.InboundConfig) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("v6core: nil inbound config")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return "", fmt.Errorf("v6core: invalid port")
	}
	ip := strings.TrimSpace(cfg.Listen)
	if ip == "" {
		return "0.0.0.0", nil
	}
	parsed := net.ParseIP(ip)
	if parsed == nil || parsed.To4() == nil {
		return "", fmt.Errorf("v6core: listen must be a valid IPv4 address")
	}
	return parsed.To4().String(), nil
}
func rejectRouting(r *core.Routing) error {
	if r == nil {
		return nil
	}
	if len(r.Outbounds) > 0 {
		return fmt.Errorf("v6core: custom outbounds are unsupported")
	}
	if len(r.Routes) > 0 {
		return fmt.Errorf("v6core: routes are unsupported")
	}
	if len(r.RuleSets) > 0 {
		return fmt.Errorf("v6core: rule_sets are unsupported")
	}
	if strings.TrimSpace(r.Final) != "" && strings.TrimSpace(r.Final) != "direct" {
		return fmt.Errorf("v6core: routing final must be direct")
	}
	return nil
}
func certFromRaw(raw map[string]any) CertSpec {
	return CertSpec{Mode: strings.ToLower(strings.TrimSpace(rawString(raw, "cert_mode"))), CertPath: rawString(raw, "cert_path"), KeyPath: rawString(raw, "key_path"), CertPEM: []byte(rawString(raw, "cert_pem")), KeyPEM: []byte(rawString(raw, "key_pem")), Identifier: rawString(raw, "cert_identifier")}
}
func requireCert(raw map[string]any) (CertSpec, error) {
	c := certFromRaw(raw)
	if c.Mode == "" {
		c.Mode = "file"
	}
	if c.Mode != "file" && c.Mode != "self" && c.Mode != "acme" {
		return CertSpec{}, fmt.Errorf("v6core: unsupported certificate mode")
	}
	switch c.Mode {
	case "file":
		if strings.TrimSpace(c.CertPath) == "" || strings.TrimSpace(c.KeyPath) == "" {
			return CertSpec{}, fmt.Errorf("v6core: certificate paths are required")
		}
	case "self":
		if len(c.CertPEM) == 0 || len(c.KeyPEM) == 0 {
			return CertSpec{}, fmt.Errorf("v6core: inline certificate is required")
		}
	case "acme":
		if strings.TrimSpace(c.Identifier) == "" {
			return CertSpec{}, fmt.Errorf("v6core: certificate identifier is required")
		}
	}
	return c, nil
}
func privateBytes(value string) ([]byte, error) {
	original := strings.TrimSpace(value)
	if original == "" {
		return nil, fmt.Errorf("v6core: private key is required")
	}
	decoders := []func(string) ([]byte, error){
		hex.DecodeString, base64.RawURLEncoding.DecodeString, base64.RawStdEncoding.DecodeString,
		base64.URLEncoding.DecodeString, base64.StdEncoding.DecodeString,
	}
	for _, decode := range decoders {
		if b, err := decode(original); err == nil && len(b) == 32 {
			return []byte(hex.EncodeToString(b)), nil
		}
	}
	return nil, fmt.Errorf("v6core: invalid private key")
}
func secretField(raw map[string]any, key string) ([]byte, error) {
	return privateBytes(rawString(raw, key))
}
func topologyArgs(raw map[string]any, args *[]string, secret *[]SecretFile, extra *[]string, hy3 bool) error {
	if v := raw["obfs"]; v != nil {
		o, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("v6core: invalid obfs")
		}
		typ := strings.ToLower(strings.TrimSpace(rawString(o, "type")))
		p := rawString(o, "password")
		if typ == "salamander" {
			if p == "" {
				return fmt.Errorf("v6core: obfs password is required")
			}
			*secret = append(*secret, SecretFile{Flag: "--hy2-obfs-file", Name: "hy2_obfs.key", Content: []byte(p)})
			*extra = append(*extra, p)
		} else if typ == "obfs2" && hy3 {
			if p == "" {
				return fmt.Errorf("v6core: obfs password is required")
			}
			*args = append(*args, "--hy3-obfs2")
			*secret = append(*secret, SecretFile{Flag: "--hy3-obfs2-file", Name: "hy3_obfs2.key", Content: []byte(p)})
			*extra = append(*extra, p)
		} else {
			return fmt.Errorf("v6core: unsupported obfs type")
		}
	}
	if n, present, err := rawDurationSecondsStrict(raw, "hop_interval", 1, 86400); err != nil {
		return err
	} else if present {
		*args = append(*args, "--hy3-hop-interval", strconv.Itoa(n))
	}
	if hasNonEmpty(raw, "hop_ports") {
		s := rawString(raw, "hop_ports")
		if s == "" {
			return fmt.Errorf("v6core: invalid hop_ports")
		}
		*args = append(*args, "--hy3-hop-ports", s)
	}
	return nil
}
func hashConfig(spec *TranslatedInbound) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%d|%s|%t", spec.Protocol, spec.ListenIP, spec.Port, spec.Network, spec.NeedsTLS)
	for _, a := range spec.Args {
		fmt.Fprintf(h, "|%s", a)
	}
	return hex.EncodeToString(h.Sum(nil))
}
func TranslateInbound(cfg *core.InboundConfig, routing *core.Routing) (*TranslatedInbound, error) {
	if cfg == nil {
		return nil, fmt.Errorf("v6core: nil inbound config")
	}
	ip, e := listenAddress(cfg)
	if e != nil {
		return nil, e
	}
	if e = rejectRouting(routing); e != nil {
		return nil, e
	}
	raw := make(map[string]any, len(cfg.Raw))
	for k, v := range cfg.Raw {
		raw[k] = v
	}
	if hasNonEmpty(raw, "chain") || hasNonEmpty(raw, "ech_keys") {
		return nil, fmt.Errorf("v6core: unsupported top-level field")
	}
	if e := validateCommonRaw(raw); e != nil {
		return nil, e
	}
	p := strings.ToLower(strings.TrimSpace(cfg.Protocol))
	if p == "" {
		p = strings.ToLower(strings.TrimSpace(rawString(raw, "protocol")))
	}
	if p == "" {
		return nil, fmt.Errorf("v6core: protocol is required")
	}
	spec := &TranslatedInbound{Protocol: p, ListenIP: ip, Port: cfg.Port, Network: "tcp"}
	switch p {
	case "vless":
		e = translateVLESS(raw, spec)
	case "anytls":
		e = translateAnyTLS(raw, spec)
	case "hysteria2", "hy2":
		spec.Protocol = "hysteria2"
		e = translateHY(raw, spec, false)
	case "shadowsocks", "ss2022":
		e = translateSS(raw, spec)
	case "tuic":
		e = translateTUIC(raw, spec)
	case "hy3":
		e = translateHY(raw, spec, true)
	case "fless":
		if _, ok := raw["server_port"]; !ok {
			raw["server_port"] = cfg.Port
		}
		e = translateFless(raw, spec)
	case "fraw":
		e = translateFraw(raw, spec)
	case "naive":
		e = translateNaive(raw, spec)
	case "mieru":
		if forbiddenMetadata(raw, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env") {
			return nil, fmt.Errorf("v6core: mieru certificate fields unsupported")
		}
		e = translateMieru(raw, spec)
	case "tsubasa":
		if forbiddenMetadata(raw, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env") {
			return nil, fmt.Errorf("v6core: tsubasa certificate fields unsupported")
		}
		e = translateTsubasa(raw, spec)
	default:
		e = fmt.Errorf("v6core: unsupported protocol %q", p)
	}
	if e != nil {
		return nil, e
	}
	spec.ConfigHash = hashConfig(spec)
	return spec, nil
}
func translateVLESS(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"security": true, "network": true, "dest": true, "server_names": true, "private_key": true, "short_ids": true, "flow": true, "max_time_diff": true, "xver": true, "fallback": true, "tls": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	if forbiddenMetadata(r, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env") {
		return fmt.Errorf("v6core: certificate fields unsupported")
	}
	if tls, present, err := rawBoolStrict(r, "tls"); err != nil {
		return err
	} else if present && tls {
		return fmt.Errorf("v6core: vless tls unsupported")
	}
	if strings.ToLower(rawString(r, "security")) != "reality" {
		return fmt.Errorf("v6core: vless requires reality")
	}
	if n := rawString(r, "network"); n != "" && strings.ToLower(n) != "tcp" {
		return fmt.Errorf("v6core: vless network unsupported")
	}
	names, ok := rawStringSlice(r, "server_names")
	if !ok || len(names) != 1 {
		return fmt.Errorf("v6core: exactly one server name is required")
	}
	dest := strings.TrimSpace(rawString(r, "dest"))
	if dest == "" {
		return fmt.Errorf("v6core: reality destination is required")
	}
	if _, portStr, err := net.SplitHostPort(dest); err != nil {
		return fmt.Errorf("v6core: invalid reality destination")
	} else if p, err := strconv.Atoi(portStr); err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("v6core: invalid reality destination port")
	}
	priv, e := secretField(r, "private_key")
	if e != nil {
		return e
	}
	ids, ok := rawStringSlice(r, "short_ids")
	if !ok || len(ids) > 1 {
		return fmt.Errorf("v6core: at most one short id is allowed")
	}
	if len(ids) > 0 {
		b, er := hex.DecodeString(ids[0])
		if er != nil || len(b) < 1 || len(b) > 8 {
			return fmt.Errorf("v6core: invalid short id")
		}
	}
	if n, present, err := rawIntStrict(r, "xver"); err != nil {
		return err
	} else if present && n != 0 {
		return fmt.Errorf("v6core: xver unsupported")
	}
	if hasNonEmpty(r, "fallback") {
		return fmt.Errorf("v6core: fallback unsupported")
	}
	flow := strings.ToLower(rawString(r, "flow"))
	if flow != "" && flow != "none" && flow != "xtls-rprx-vision" {
		return fmt.Errorf("v6core: unsupported vless flow")
	}
	s.Protocol = "vless"
	s.UsersProto = UsersProtoVLESS
	s.RealityDest = dest
	s.VLESSFlow = flow
	s.NeedsTLS = false
	s.Args = []string{"--tls13-mode", "vless", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback", "--reality-sni", names[0], "--reality-fallback", dest}
	if len(ids) > 0 {
		s.Args = append(s.Args, "--reality-short-id", ids[0])
	}
	s.SecretFiles = []SecretFile{{Flag: "--reality-private-key-file", Name: "reality.key", Content: priv}}
	s.ExtraSecrets = append(s.ExtraSecrets, strings.TrimSpace(rawString(r, "private_key")))
	if n, present, err := rawIntStrict(r, "max_time_diff"); err != nil {
		return err
	} else if present {
		if n < 1 || n > 3600 {
			return fmt.Errorf("v6core: max_time_diff out of range")
		}
		s.Args = append(s.Args, "--reality-max-time-diff-s", strconv.Itoa(n))
	}
	return nil
}
func translateAnyTLS(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"network": true, "security": true, "tls": true, "padding_scheme": true, "fallback": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	if n := rawString(r, "network"); n != "" && strings.ToLower(n) != "tcp" {
		return fmt.Errorf("v6core: anytls network unsupported")
	}
	if b, present, err := rawBoolStrict(r, "tls"); err != nil {
		return err
	} else if present && !b {
		return fmt.Errorf("v6core: anytls requires tls")
	}
	if strings.ToLower(rawString(r, "security")) == "reality" {
		return fmt.Errorf("v6core: anytls reality unsupported")
	}
	if hasNonEmpty(r, "padding_scheme") || hasNonEmpty(r, "fallback") || hasNonEmpty(r, "reality_settings") {
		return fmt.Errorf("v6core: anytls field unsupported")
	}
	c, e := requireCert(r)
	if e != nil {
		return e
	}
	s.Protocol = "anytls"
	s.UsersProto = UsersProtoAnyTLS
	s.NeedsTLS = true
	s.Cert = c
	s.Args = []string{"--tls13-mode", "anytls", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback"}
	return nil
}
func translateHY(r map[string]any, s *TranslatedInbound, hy3 bool) error {
	allowed := map[string]bool{"network": true, "obfs": true, "hop_ports": true, "hop_interval": true, "ignore_client_bandwidth": true, "udp_timeout": true, "up_mbps": true, "down_mbps": true, "bandwidth_cap_mbps": true, "adaptive_brutal": true, "hy3_caps": true, "hy3_mode": true, "udp_queue_size": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	if n := rawString(r, "network"); n != "" && strings.ToLower(n) != "udp" {
		return fmt.Errorf("v6core: hy2/hy3 network unsupported")
	}
	for _, k := range []string{"up_mbps", "down_mbps", "bandwidth_cap_mbps"} {
		n, present, err := rawIntStrict(r, k)
		if err != nil {
			return err
		}
		if present && n < 0 {
			return fmt.Errorf("v6core: %s must be non-negative", k)
		}
		if present && n > 0 {
			return fmt.Errorf("v6core: %s unsupported", k)
		}
	}
	if b, present, err := rawBoolStrict(r, "ignore_client_bandwidth"); err != nil {
		return err
	} else if present && b {
		return fmt.Errorf("v6core: ignore_client_bandwidth unsupported")
	}
	if b, present, err := rawBoolStrict(r, "adaptive_brutal"); err != nil {
		return err
	} else if present && b {
		return fmt.Errorf("v6core: adaptive brutal unsupported")
	}
	if hasNonEmpty(r, "udp_queue_size") {
		return fmt.Errorf("v6core: udp queue size unsupported")
	}
	if !hy3 && hasNonEmpty(r, "hy3_caps") {
		return fmt.Errorf("v6core: hy3 capabilities unsupported")
	}
	if !hy3 && hasNonEmpty(r, "hy3_mode") {
		return fmt.Errorf("v6core: hy3 mode unsupported")
	}
	hasTCPFallback := false
	hasPortpool, hasObfs2 := false, false
	if hy3 {
		mode := strings.ToLower(rawString(r, "hy3_mode"))
		if mode != "" && mode != "turbo" {
			return fmt.Errorf("v6core: hy3 mode unsupported")
		}
		if v := r["hy3_caps"]; v != nil {
			var caps []string
			switch x := v.(type) {
			case []string:
				caps = make([]string, len(x))
				for i, cap := range x {
					caps[i] = strings.ToLower(strings.TrimSpace(cap))
				}
			case string:
				if strings.TrimSpace(x) != "" {
					for _, c := range strings.Split(x, ",") {
						caps = append(caps, strings.ToLower(strings.TrimSpace(c)))
					}
				}
			case []any:
				for _, z := range x {
					q, ok := z.(string)
					if !ok {
						return fmt.Errorf("v6core: invalid hy3 capabilities")
					}
					caps = append(caps, strings.ToLower(strings.TrimSpace(q)))
				}
			default:
				return fmt.Errorf("v6core: invalid hy3 capabilities")
			}
			for _, cap := range caps {
				if cap != "fec" && cap != "obfs2" && cap != "portpool" && cap != "tcp-fallback" {
					return fmt.Errorf("v6core: unsupported hy3 capability")
				}
				if cap == "tcp-fallback" {
					hasTCPFallback = true
				}
				if cap == "portpool" {
					hasPortpool = true
				}
				if cap == "obfs2" {
					hasObfs2 = true
				}
			}
		}
	}
	if hasPortpool && !hasNonEmpty(r, "hop_ports") {
		return fmt.Errorf("v6core: hy3 portpool requires hop_ports")
	}
	if hasObfs2 {
		o, ok := r["obfs"].(map[string]any)
		if !ok || strings.ToLower(strings.TrimSpace(rawString(o, "type"))) != "obfs2" {
			return fmt.Errorf("v6core: hy3 obfs2 requires obfs type obfs2")
		}
	}
	c, e := requireCert(r)
	if e != nil {
		return e
	}
	s.Protocol = map[bool]string{false: "hysteria2", true: "hy3"}[hy3]
	s.UsersProto = map[bool]UsersProto{false: UsersProtoHysteria2, true: UsersProtoHY3}[hy3]
	s.NeedsTLS = true
	s.Network = "udp"
	s.Cert = c
	s.Args = []string{"--proto", "hy2"}
	if hy3 {
		s.Args = append(s.Args, "--hy3")
	}
	s.Args = append(s.Args, "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback", "--quic-cc", "bbr")
	if e = topologyArgs(r, &s.Args, &s.SecretFiles, &s.ExtraSecrets, hy3); e != nil {
		return e
	}
	if n, present, err := rawDurationSecondsStrict(r, "udp_timeout", 1, 3600); err != nil {
		return err
	} else if present {
		s.Args = append(s.Args, "--idle-timeout-s", strconv.Itoa(n))
	}
	if hy3 && hasTCPFallback {
		s.Args = append(s.Args, "--hy3-tcp-fallback")
	}
	return nil
}
func translateSS(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"method": true, "cipher": true, "password": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	if forbiddenMetadata(r, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env") {
		return fmt.Errorf("v6core: certificate fields unsupported")
	}
	method := rawString(r, "method")
	if method == "" {
		method = rawString(r, "cipher")
	}
	keyLen := 0
	if method == "2022-blake3-aes-128-gcm" {
		keyLen = 16
	}
	if method == "2022-blake3-aes-256-gcm" {
		keyLen = 32
	}
	if keyLen == 0 {
		return fmt.Errorf("v6core: unsupported shadowsocks method")
	}
	p := rawString(r, "password")
	b, e := base64.StdEncoding.DecodeString(p)
	if e != nil || len(b) != keyLen {
		return fmt.Errorf("v6core: invalid shadowsocks key")
	}
	s.Protocol = "shadowsocks"
	s.UsersProto = UsersProtoSS2022AES
	s.SS2022Method = method
	s.SS2022KeyLen = keyLen
	s.SS2022ServerB64 = p
	s.ExtraSecrets = append(s.ExtraSecrets, p)
	s.Network = "tcp"
	s.Args = []string{"--proto", "ss2022", "--ss-method", method, "--udp", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback"}
	return nil
}
