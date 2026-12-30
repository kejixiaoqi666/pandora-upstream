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
	// 即使 cfg.Protocol 已设，也先严格校验公共元数据字段，拒绝 null/非字符串/非布尔/非整数/非法容器。
	for _, key := range []string{"protocol", "listen_ip", "server_name", "fingerprint", "public_key", "cert_challenge", "dns_provider"} {
		if _, _, err := rawStringStrict(raw, key); err != nil {
			return err
		}
	}
	if _, _, err := rawBoolStrict(raw, "allow_insecure"); err != nil {
		return err
	}
	if _, _, err := rawIntStrict(raw, "server_port"); err != nil {
		return err
	}
	if err := validateCommonStringMap(raw, "dns_env"); err != nil {
		return err
	}
	if err := validateOptionalStringSlice(raw, "candidate_ips"); err != nil {
		return err
	}
	for _, key := range []string{"speed_limit_kbps", "bandwidth_limit_mbps"} {
		value, present, err := rawIntStrict(raw, key)
		if err != nil {
			return err
		}
		if present && value != 0 {
			return fmt.Errorf("v6core: %s unsupported", key)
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
func certFromRaw(raw map[string]any) (CertSpec, error) {
	mode, _, err := rawStringStrict(raw, "cert_mode")
	if err != nil {
		return CertSpec{}, err
	}
	certPath, _, err := rawStringStrict(raw, "cert_path")
	if err != nil {
		return CertSpec{}, err
	}
	keyPath, _, err := rawStringStrict(raw, "key_path")
	if err != nil {
		return CertSpec{}, err
	}
	certPEM, _, err := rawStringStrict(raw, "cert_pem")
	if err != nil {
		return CertSpec{}, err
	}
	keyPEM, _, err := rawStringStrict(raw, "key_pem")
	if err != nil {
		return CertSpec{}, err
	}
	identifier, _, err := rawStringStrict(raw, "cert_identifier")
	if err != nil {
		return CertSpec{}, err
	}
	return CertSpec{
		Mode:       strings.ToLower(strings.TrimSpace(mode)),
		CertPath:   certPath,
		KeyPath:    keyPath,
		CertPEM:    []byte(certPEM),
		KeyPEM:     []byte(keyPEM),
		Identifier: identifier,
	}, nil
}
func requireCert(raw map[string]any) (CertSpec, error) {
	c, err := certFromRaw(raw)
	if err != nil {
		return CertSpec{}, err
	}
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
func secretField(raw map[string]any, key string) ([]byte, string, error) {
	s, _, err := rawStringStrict(raw, key)
	if err != nil {
		return nil, "", err
	}
	b, err := privateBytes(s)
	if err != nil {
		return nil, "", err
	}
	return b, s, nil
}
func topologyArgs(raw map[string]any, args *[]string, secret *[]SecretFile, extra *[]string, hy3 bool) error {
	if v := raw["obfs"]; v != nil {
		o, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("v6core: invalid obfs")
		}
		typRaw, _, err := rawStringStrict(o, "type")
		if err != nil {
			return err
		}
		p, _, err := rawStringStrict(o, "password")
		if err != nil {
			return err
		}
		typ := strings.ToLower(strings.TrimSpace(typRaw))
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
	if s, present, err := rawStringStrict(raw, "hop_ports"); err != nil {
		return err
	} else if present && strings.TrimSpace(s) != "" {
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
	fmt.Fprintf(h, "|%x|%x", sha256.Sum256([]byte(spec.ClassicPassword)), sha256.Sum256([]byte(spec.SS2022ServerB64)))
	for _, file := range spec.SecretFiles {
		fmt.Fprintf(h, "|%s:%x", file.Flag, sha256.Sum256(file.Content))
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

	raw := make(map[string]any, len(cfg.Raw))
	for k, v := range cfg.Raw {
		raw[k] = v
	}
	if chainRaw, _, err := rawStringStrict(raw, "chain"); err != nil {
		return nil, err
	} else if strings.TrimSpace(chainRaw) != "" {
		return nil, fmt.Errorf("v6core: unsupported top-level field")
	}
	if hasNonEmpty(raw, "ech_keys") {
		return nil, fmt.Errorf("v6core: unsupported top-level field")
	}
	if e := validateCommonRaw(raw); e != nil {
		return nil, e
	}
	p := strings.ToLower(strings.TrimSpace(cfg.Protocol))
	if p == "" {
		rawProto, _, err := rawStringStrict(raw, "protocol")
		if err != nil {
			return nil, err
		}
		p = strings.ToLower(strings.TrimSpace(rawProto))
	}
	if p == "" {
		return nil, fmt.Errorf("v6core: protocol is required")
	}
	spec := &TranslatedInbound{Protocol: p, ListenIP: ip, Port: cfg.Port, Network: "tcp"}
	switch p {
	case "vmess", "shadowtls", "socks", "http", "juicity":
		e = translateExtra(raw, spec)
	case "vless":
		e = translateVLESS(raw, spec)
	case "anytls":
		e = translateAnyTLS(raw, spec)
	case "trojan":
		e = translateTrojan(raw, spec)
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
	if err := translateRouting(raw, routing, spec); err != nil {
		return nil, err
	}
	if p == "tsubasa" && routingContent(spec) != nil {
		return nil, fmt.Errorf("v6core: tsubasa routing unsupported")
	}
	spec.ConfigHash = hashConfig(spec)
	return spec, nil
}
func translateVLESS(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{
		"security": true, "network": true, "dest": true, "server_names": true,
		"private_key": true, "short_ids": true, "flow": true, "max_time_diff": true,
		"xver": true, "fallback": true, "tls": true,
		"grpc_service_name": true, "service_name": true, "grpc_host": true,
		"xhttp_path": true, "path": true, "xhttp_host": true, "xhttp_mode": true, "mode": true, "host": true,
	}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	tlsBool, tlsPresent, err := rawBoolStrict(r, "tls")
	if err != nil {
		return err
	}
	secRaw, _, err := rawStringStrict(r, "security")
	if err != nil {
		return err
	}
	sec := strings.ToLower(strings.TrimSpace(secRaw))
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	netType := strings.ToLower(strings.TrimSpace(netRaw))
	if netType == "" {
		netType = "tcp"
	}
	if netType != "tcp" && netType != "grpc" && netType != "xhttp" {
		return fmt.Errorf("v6core: vless network unsupported")
	}
	if n, present, err := rawIntStrict(r, "xver"); err != nil {
		return err
	} else if present && n != 0 {
		return fmt.Errorf("v6core: xver unsupported")
	}
	if fb, _, err := rawStringStrict(r, "fallback"); err != nil {
		return err
	} else if strings.TrimSpace(fb) != "" {
		return fmt.Errorf("v6core: fallback unsupported")
	}
	flowRaw, _, err := rawStringStrict(r, "flow")
	if err != nil {
		return err
	}
	flow := strings.ToLower(strings.TrimSpace(flowRaw))
	if flow != "" && flow != "none" && flow != "xtls-rprx-vision" {
		return fmt.Errorf("v6core: unsupported vless flow")
	}
	if netType != "tcp" && flow == "xtls-rprx-vision" {
		return fmt.Errorf("v6core: vless vision requires tcp network")
	}
	var transportArgs []string
	switch netType {
	case "tcp":
		for _, k := range []string{"grpc_service_name", "service_name", "grpc_host", "xhttp_path", "path", "xhttp_host", "xhttp_mode", "mode", "host"} {
			if hasNonEmpty(r, k) {
				return fmt.Errorf("v6core: vless field %q requires grpc or xhttp network", k)
			}
		}
		transportArgs = []string{"--tls13-mode", "vless"}
	case "grpc":
		for _, k := range []string{"xhttp_path", "path", "xhttp_host", "xhttp_mode", "mode"} {
			if hasNonEmpty(r, k) {
				return fmt.Errorf("v6core: vless grpc rejects xhttp field %q", k)
			}
		}
		svc, host, err := extractVLESSGRPCParams(r)
		if err != nil {
			return err
		}
		transportArgs = []string{"--proto", "vless-grpc", "--grpc-service", svc}
		if host != "" {
			transportArgs = append(transportArgs, "--grpc-host", host)
		}
	case "xhttp":
		for _, k := range []string{"grpc_service_name", "service_name", "grpc_host"} {
			if hasNonEmpty(r, k) {
				return fmt.Errorf("v6core: vless xhttp rejects grpc field %q", k)
			}
		}
		if sec == "reality" {
			return fmt.Errorf("v6core: vless xhttp reality unsupported")
		}
		xp, host, mode, err := extractVLESSXHTTPParams(r)
		if err != nil {
			return err
		}
		transportArgs = []string{"--proto", "vless-xhttp", "--xhttp-path", xp, "--xhttp-mode", mode}
		if host != "" {
			transportArgs = append(transportArgs, "--xhttp-host", host)
		}
	}

	// REALITY 与 TLS 互斥；二者均未启用则拒绝明文 VLESS。
	if sec == "reality" {
		if forbiddenMetadata(r, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env") {
			return fmt.Errorf("v6core: certificate fields unsupported")
		}
		if tlsPresent && tlsBool {
			return fmt.Errorf("v6core: vless tls and reality are mutually exclusive")
		}
		names, ok := rawStringSlice(r, "server_names")
		if !ok || len(names) != 1 {
			return fmt.Errorf("v6core: exactly one server name is required")
		}
		destRaw, _, err := rawStringStrict(r, "dest")
		if err != nil {
			return err
		}
		dest := strings.TrimSpace(destRaw)
		if dest == "" {
			return fmt.Errorf("v6core: reality destination is required")
		}
		if _, portStr, err := net.SplitHostPort(dest); err != nil {
			return fmt.Errorf("v6core: invalid reality destination")
		} else if p, err := strconv.Atoi(portStr); err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("v6core: invalid reality destination port")
		}
		priv, privRaw, e := secretField(r, "private_key")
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
		s.Protocol = "vless"
		s.UsersProto = UsersProtoVLESS
		s.RealityDest = dest
		s.VLESSFlow = flow
		s.NeedsTLS = false
		s.Network = "tcp"
		s.Args = append(transportArgs, "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback", "--reality-sni", names[0], "--reality-fallback", dest)
		if len(ids) > 0 {
			s.Args = append(s.Args, "--reality-short-id", ids[0])
		}
		s.SecretFiles = []SecretFile{{Flag: "--reality-private-key-file", Name: "reality.key", Content: priv}}
		s.ExtraSecrets = append(s.ExtraSecrets, strings.TrimSpace(privRaw))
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
	if (tlsPresent && tlsBool) || sec == "tls" {
		if tlsPresent && !tlsBool {
			return fmt.Errorf("v6core: vless tls conflicts with security=tls")
		}
		if sec != "" && sec != "none" && sec != "tls" {
			return fmt.Errorf("v6core: unsupported vless security %q", sec)
		}
		for _, k := range []string{"dest", "private_key"} {
			if val, _, err := rawStringStrict(r, k); err != nil {
				return err
			} else if strings.TrimSpace(val) != "" {
				return fmt.Errorf("v6core: vless tls rejects reality field %q", k)
			}
		}
		for _, k := range []string{"server_names", "short_ids", "max_time_diff"} {
			if hasNonEmpty(r, k) {
				return fmt.Errorf("v6core: vless tls rejects reality field %q", k)
			}
		}
		c, e := requireCert(r)
		if e != nil {
			return e
		}
		s.Protocol = "vless"
		s.UsersProto = UsersProtoVLESS
		s.NeedsTLS = true
		s.Cert = c
		s.VLESSFlow = flow
		s.Network = "tcp"
		s.Args = append(transportArgs, "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback")
		return nil
	}
	return fmt.Errorf("v6core: vless requires tls or reality")
}
func translateAnyTLS(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"network": true, "security": true, "tls": true, "padding_scheme": true, "fallback": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "tcp" {
		return fmt.Errorf("v6core: anytls network unsupported")
	}
	if b, present, err := rawBoolStrict(r, "tls"); err != nil {
		return err
	} else if present && !b {
		return fmt.Errorf("v6core: anytls requires tls")
	}
	secRaw, _, err := rawStringStrict(r, "security")
	if err != nil {
		return err
	}
	if strings.ToLower(strings.TrimSpace(secRaw)) == "reality" {
		return fmt.Errorf("v6core: anytls reality unsupported")
	}
	if fb, _, err := rawStringStrict(r, "fallback"); err != nil {
		return err
	} else if strings.TrimSpace(fb) != "" {
		return fmt.Errorf("v6core: anytls field unsupported")
	}
	if hasNonEmpty(r, "padding_scheme") || hasNonEmpty(r, "reality_settings") {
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

const maxHYBandwidthMbps = 100000

func rawStrictNonNegInt(r map[string]any, key string, maxVal int) (int, bool, error) {
	n, present, err := rawIntStrict(r, key)
	if err != nil {
		return 0, true, err
	}
	if n < 0 {
		return 0, true, fmt.Errorf("v6core: %s must be non-negative", key)
	}
	if n > maxVal {
		return 0, true, fmt.Errorf("v6core: %s out of range (max %d)", key, maxVal)
	}
	return n, present, nil
}
func translateHY(r map[string]any, s *TranslatedInbound, hy3 bool) error {
	allowed := map[string]bool{"network": true, "obfs": true, "hop_ports": true, "hop_interval": true, "ignore_client_bandwidth": true, "udp_timeout": true, "up_mbps": true, "down_mbps": true, "bandwidth_cap_mbps": true, "adaptive_brutal": true, "hy3_caps": true, "hy3_mode": true, "udp_queue_size": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "udp" {
		return fmt.Errorf("v6core: hy2/hy3 network unsupported")
	}
	upMbps, _, err := rawStrictNonNegInt(r, "up_mbps", maxHYBandwidthMbps)
	if err != nil {
		return err
	}
	downMbps, _, err := rawStrictNonNegInt(r, "down_mbps", maxHYBandwidthMbps)
	if err != nil {
		return err
	}
	if n, present, err := rawIntStrict(r, "bandwidth_cap_mbps"); err != nil {
		return err
	} else if present && n < 0 {
		return fmt.Errorf("v6core: bandwidth_cap_mbps must be non-negative")
	} else if present && n > 0 {
		return fmt.Errorf("v6core: bandwidth_cap_mbps unsupported")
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
	if !hy3 {
		if m, _, err := rawStringStrict(r, "hy3_mode"); err != nil {
			return err
		} else if strings.TrimSpace(m) != "" {
			return fmt.Errorf("v6core: hy3 mode unsupported")
		}
	}
	hasTCPFallback := false
	hasPortpool, hasObfs2 := false, false
	if hy3 {
		modeRaw, _, err := rawStringStrict(r, "hy3_mode")
		if err != nil {
			return err
		}
		mode := strings.ToLower(strings.TrimSpace(modeRaw))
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
	hopPorts, _, err := rawStringStrict(r, "hop_ports")
	if err != nil {
		return err
	}
	if hasPortpool && strings.TrimSpace(hopPorts) == "" {
		return fmt.Errorf("v6core: hy3 portpool requires hop_ports")
	}
	if hasObfs2 {
		o, ok := r["obfs"].(map[string]any)
		if !ok {
			return fmt.Errorf("v6core: hy3 obfs2 requires obfs type obfs2")
		}
		typ, _, err := rawStringStrict(o, "type")
		if err != nil {
			return err
		}
		if strings.ToLower(strings.TrimSpace(typ)) != "obfs2" {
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
	if upMbps > 0 {
		s.Args = append(s.Args, "--hy2-up-mbps", strconv.Itoa(upMbps))
	}
	if downMbps > 0 {
		s.Args = append(s.Args, "--hy2-down-mbps", strconv.Itoa(downMbps))
	}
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
	// 先分别完成 method 与 cipher 类型校验，防止 method 合法时跳过畸形 cipher。
	method, _, err := rawStringStrict(r, "method")
	if err != nil {
		return err
	}
	cipher, _, err := rawStringStrict(r, "cipher")
	if err != nil {
		return err
	}
	if method != "" && cipher != "" && method != cipher {
		return fmt.Errorf("v6core: conflicting shadowsocks methods")
	}
	if method == "" {
		method = cipher
	}
	if method == "aes-128-gcm" || method == "aes-256-gcm" || method == "chacha20-ietf-poly1305" {
		return translateClassicSS(r, s)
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
	p, _, err := rawStringStrict(r, "password")
	if err != nil {
		return err
	}
	// Go 的 base64.StdEncoding 会静默忽略 \r/\n，必须在解码前拒绝空白与控制字符以防 users.tab 注入。
	if strings.ContainsAny(p, " \t\r\n\x00") {
		return fmt.Errorf("v6core: invalid shadowsocks key")
	}
	b, e := base64.StdEncoding.DecodeString(p)
	if e != nil || len(b) != keyLen {
		return fmt.Errorf("v6core: invalid shadowsocks key")
	}
	norm := base64.StdEncoding.EncodeToString(b)
	s.Protocol = "shadowsocks"
	s.UsersProto = UsersProtoSS2022AES
	s.SS2022Method = method
	s.SS2022KeyLen = keyLen
	s.SS2022ServerB64 = norm
	s.ExtraSecrets = append(s.ExtraSecrets, p)
	s.Network = "tcp"
	s.Args = []string{"--proto", "ss2022", "--ss-method", method, "--udp", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback"}
	return nil
}
