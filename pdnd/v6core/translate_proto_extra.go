package v6core

import (
	"encoding/base64"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const shadowTLSMaxPasswordBytes = 4096

// translateExtra 按 s.Protocol 分派新增对齐协议（vmess / shadowtls / socks / http）的严格校验与参数翻译。
func translateExtra(r map[string]any, s *TranslatedInbound) error {
	if s == nil {
		return fmt.Errorf("v6core: nil translated inbound")
	}
	switch s.Protocol {
	case "vmess":
		return translateVMess(r, s)
	case "shadowtls":
		return translateShadowTLS(r, s)
	case "socks":
		return translatePlainProxy(r, s, "socks", "socks5", UsersProtoSOCKS)
	case "http":
		return translatePlainProxy(r, s, "http", "http-connect", UsersProtoHTTP)
	case "juicity":
		return translateJuicity(r, s)
	default:
		return fmt.Errorf("v6core: unsupported protocol %q", s.Protocol)
	}
}

// translateClassicSS 翻译经典 AEAD Shadowsocks（目前仅支持 aes-128-gcm）入站并强制走单核 users.tab。
func translateClassicSS(r map[string]any, s *TranslatedInbound) error {
	if s == nil {
		return fmt.Errorf("v6core: nil translated inbound")
	}
	allowed := map[string]bool{"method": true, "cipher": true, "password": true}
	if err := rejectUnknown(r, allowed); err != nil {
		return err
	}
	if forbiddenMetadata(r, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env") {
		return fmt.Errorf("v6core: certificate fields unsupported")
	}
	methodRaw, _, err := rawStringStrict(r, "method")
	if err != nil {
		return err
	}
	cipherRaw, _, err := rawStringStrict(r, "cipher")
	if err != nil {
		return err
	}
	method := strings.ToLower(strings.TrimSpace(methodRaw))
	cipherName := strings.ToLower(strings.TrimSpace(cipherRaw))
	if method != "" && cipherName != "" && method != cipherName {
		return fmt.Errorf("v6core: conflicting shadowsocks method and cipher")
	}
	if method == "" {
		method = cipherName
	}
	if method != "aes-128-gcm" && method != "aes-256-gcm" && method != "chacha20-ietf-poly1305" {
		return fmt.Errorf("v6core: unsupported classic shadowsocks method")
	}
	pw, _, err := rawStringStrict(r, "password")
	if err != nil {
		return err
	}
	if strings.ContainsAny(pw, "\t\r\n\x00") {
		return fmt.Errorf("v6core: invalid shadowsocks password")
	}
	s.Protocol = "shadowsocks"
	s.UsersProto = UsersProtoSSClassicAES128
	s.SS2022Method = ""
	s.SS2022KeyLen = 0
	s.SS2022ServerB64 = ""
	s.NeedsTLS = false
	s.Network = "tcp"
	if pw != "" {
		s.ClassicPassword = pw
		s.ExtraSecrets = append(s.ExtraSecrets, pw)
	}
	s.Args = []string{
		"--proto", "ss2022",
		"--ss-method", method,
		"--udp",
		"--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)),
		"--allow-non-loopback",
	}
	return nil
}

func translateVMess(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{
		"network":            true,
		"transport":          true,
		"tls":                true,
		"security":           true,
		"ws_path":            true,
		"path":               true,
		"ws_settings":        true,
		"transport_settings": true,
		"sni":                true,
		"alterId":            true,
	}
	if err := rejectUnknown(r, allowed); err != nil {
		return err
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	transRaw, _, err := rawStringStrict(r, "transport")
	if err != nil {
		return err
	}
	netName := normalizeVMessNetwork(netRaw)
	transName := normalizeVMessNetwork(transRaw)
	if netName != "" && transName != "" && netName != transName {
		return fmt.Errorf("v6core: conflicting vmess network and transport")
	}
	if netName == "" {
		netName = transName
	}
	if netName == "" {
		netName = "tcp"
	}
	if netName != "tcp" && netName != "ws" {
		return fmt.Errorf("v6core: vmess network unsupported")
	}
	isWS := netName == "ws"

	if _, hasAlter := r["alterId"]; hasAlter {
		alter, present, err := rawIntStrict(r, "alterId")
		if err != nil {
			return fmt.Errorf("v6core: vmess alterId unsupported")
		}
		if present && alter != 0 {
			return fmt.Errorf("v6core: vmess alterId unsupported")
		}
	}

	secRaw, _, err := rawStringStrict(r, "security")
	if err != nil {
		return err
	}
	sec := strings.ToLower(strings.TrimSpace(secRaw))
	switch sec {
	case "", "auto", "aes-128-gcm", "chacha20-poly1305":
	case "reality":
		return fmt.Errorf("v6core: vmess reality unsupported")
	default:
		return fmt.Errorf("v6core: unsupported vmess security")
	}

	tlsBool, tlsPresent, err := rawBoolStrict(r, "tls")
	if err != nil {
		return err
	}

	hasCert := forbiddenMetadata(r, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env")
	wantTLS := tlsBool || (!tlsPresent && hasCert)

	var cert CertSpec
	if wantTLS {
		cert, err = requireCert(r)
		if err != nil {
			return err
		}
	} else if hasCert {
		return fmt.Errorf("v6core: certificate fields unsupported without tls")
	}

	sniRaw, _, err := rawStringStrict(r, "sni")
	if err != nil {
		return err
	}
	serverNameRaw, _, err := rawStringStrict(r, "server_name")
	if err != nil {
		return err
	}
	sni := sniRaw
	if sni != "" {
		if !wantTLS {
			return fmt.Errorf("v6core: vmess sni requires tls")
		}
		if err := validateOptionalSNI(sni); err != nil {
			return err
		}
	} else {
		sni = serverNameRaw
		if wantTLS && sni != "" {
			if err := validateOptionalSNI(sni); err != nil {
				return err
			}
		}
	}

	wsPath := ""
	if isWS {
		wsPath, err = extractExtraWSPath(r)
		if err != nil {
			return err
		}
	} else {
		if err := rejectVMessWSFields(r); err != nil {
			return err
		}
	}

	s.Protocol = "vmess"
	s.UsersProto = UsersProtoVMess
	s.NeedsTLS = wantTLS
	s.Cert = cert
	s.Network = "tcp"
	s.Args = []string{
		"--proto", "vmess",
		"--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)),
		"--allow-non-loopback",
	}
	if isWS {
		s.Args = append(s.Args, "--ws-path", wsPath)
	}
	if wantTLS && sni != "" {
		s.Args = append(s.Args, "--tls13-sni", sni)
	}
	return nil
}

func normalizeVMessNetwork(raw string) string {
	n := strings.ToLower(strings.TrimSpace(raw))
	if n == "websocket" {
		return "ws"
	}
	return n
}

func validateOptionalSNI(sni string) error {
	for i := 0; i < len(sni); i++ {
		c := sni[i]
		if c <= 0x20 || c == 0x7f || c == '/' || c == '\\' {
			return fmt.Errorf("v6core: invalid sni")
		}
	}
	return nil
}

func validateExtraWSPath(raw string) (string, error) {
	if raw == "" {
		return "/", nil
	}
	if len(raw) > 256 || raw[0] != '/' {
		return "", fmt.Errorf("v6core: invalid ws_path")
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < 0x21 || c > 0x7e {
			return "", fmt.Errorf("v6core: invalid characters in ws_path")
		}
	}
	return raw, nil
}

func extractWSPathFromObj(raw map[string]any, key string) (string, bool, error) {
	v, ok := raw[key]
	if !ok {
		return "", false, nil
	}
	switch obj := v.(type) {
	case map[string]any:
		if obj == nil {
			return "", true, fmt.Errorf("v6core: %s must be an object", key)
		}
		for k := range obj {
			if k != "path" {
				return "", true, fmt.Errorf("v6core: unsupported %s field %q", key, k)
			}
		}
		p, present, err := rawStringStrict(obj, "path")
		if err != nil {
			return "", true, err
		}
		if !present {
			return "", false, nil
		}
		return p, true, nil
	case map[string]string:
		if obj == nil {
			return "", true, fmt.Errorf("v6core: %s must be an object", key)
		}
		for k := range obj {
			if k != "path" {
				return "", true, fmt.Errorf("v6core: unsupported %s field %q", key, k)
			}
		}
		p, present := obj["path"]
		return p, present, nil
	default:
		return "", true, fmt.Errorf("v6core: %s must be an object", key)
	}
}

func extractExtraWSPath(r map[string]any) (string, error) {
	chosen := ""
	for _, key := range []string{"ws_path", "path"} {
		p, present, err := rawStringStrict(r, key)
		if err != nil {
			return "", err
		}
		if !present || p == "" {
			continue
		}
		valid, err := validateExtraWSPath(p)
		if err != nil {
			return "", err
		}
		if chosen != "" && chosen != valid {
			return "", fmt.Errorf("v6core: conflicting ws_path values")
		}
		chosen = valid
	}
	for _, key := range []string{"ws_settings", "transport_settings"} {
		p, present, err := extractWSPathFromObj(r, key)
		if err != nil {
			return "", err
		}
		if !present || p == "" {
			continue
		}
		valid, err := validateExtraWSPath(p)
		if err != nil {
			return "", err
		}
		if chosen != "" && chosen != valid {
			return "", fmt.Errorf("v6core: conflicting ws_path values")
		}
		chosen = valid
	}
	if chosen == "" {
		return "/", nil
	}
	return chosen, nil
}

func rejectVMessWSFields(r map[string]any) error {
	for _, key := range []string{"ws_path", "path"} {
		p, present, err := rawStringStrict(r, key)
		if err != nil {
			return err
		}
		if present && strings.TrimSpace(p) != "" {
			return fmt.Errorf("v6core: vmess %s requires ws network", key)
		}
	}
	for _, key := range []string{"ws_settings", "transport_settings"} {
		if _, ok := r[key]; !ok {
			continue
		}
		if hasNonEmpty(r, key) {
			return fmt.Errorf("v6core: vmess %s requires ws network", key)
		}
	}
	return nil
}

func translateShadowTLS(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{
		"network":          true,
		"version":          true,
		"password":         true,
		"server":           true,
		"handshake_server": true,
		"method":           true,
		"cipher":           true,
		"server_psk":       true,
		"ss_password":      true,
		"strict":           true,
		"wildcard_sni":     true,
	}
	if err := rejectUnknown(r, allowed); err != nil {
		return err
	}
	if forbiddenMetadata(r, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env") {
		return fmt.Errorf("v6core: certificate fields unsupported")
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "tcp" {
		return fmt.Errorf("v6core: shadowtls network unsupported")
	}
	if ver, present, err := rawIntStrict(r, "version"); err != nil {
		return err
	} else if present && ver != 3 {
		return fmt.Errorf("v6core: shadowtls supports version 3 only")
	}
	if strict, present, err := rawBoolStrict(r, "strict"); err != nil {
		return err
	} else if present && !strict {
		return fmt.Errorf("v6core: shadowtls requires strict mode")
	}
	wildcardRaw, _, err := rawStringStrict(r, "wildcard_sni")
	if err != nil {
		return err
	}
	if wc := strings.ToLower(strings.TrimSpace(wildcardRaw)); wc != "" && wc != "off" {
		return fmt.Errorf("v6core: shadowtls wildcard_sni unsupported")
	}

	// 外层 ShadowTLS v3 口令写入 0600 文件并通过 ExtraSecrets 脱敏，严禁进 argv 或错误信息。
	pw, _, err := rawStringStrict(r, "password")
	if err != nil {
		return err
	}
	if strings.TrimSpace(pw) == "" || len(pw) > shadowTLSMaxPasswordBytes || !utf8.ValidString(pw) || strings.IndexFunc(pw, unicode.IsControl) >= 0 {
		return fmt.Errorf("v6core: invalid shadowtls password")
	}

	serverRaw, _, err := rawStringStrict(r, "server")
	if err != nil {
		return err
	}
	hsRaw, _, err := rawStringStrict(r, "handshake_server")
	if err != nil {
		return err
	}
	if strings.TrimSpace(serverRaw) != "" && strings.TrimSpace(hsRaw) != "" && strings.TrimSpace(serverRaw) != strings.TrimSpace(hsRaw) {
		return fmt.Errorf("v6core: conflicting shadowtls handshake server")
	}
	targetRaw := serverRaw
	if strings.TrimSpace(targetRaw) == "" {
		targetRaw = hsRaw
	}
	handshake, err := validateShadowTLSHandshake(targetRaw)
	if err != nil {
		return err
	}

	// 内层固定走 SS2022 AES 包装，与 rn_server_bin --shadowtls-* 约束一致。
	methodRaw, _, err := rawStringStrict(r, "method")
	if err != nil {
		return err
	}
	cipherRaw, _, err := rawStringStrict(r, "cipher")
	if err != nil {
		return err
	}
	method := strings.ToLower(strings.TrimSpace(methodRaw))
	cipherName := strings.ToLower(strings.TrimSpace(cipherRaw))
	if method != "" && cipherName != "" && method != cipherName {
		return fmt.Errorf("v6core: conflicting shadowsocks method and cipher")
	}
	if method == "" {
		method = cipherName
	}
	keyLen := 0
	switch method {
	case "2022-blake3-aes-128-gcm":
		keyLen = 16
	case "2022-blake3-aes-256-gcm":
		keyLen = 32
	default:
		return fmt.Errorf("v6core: shadowtls requires ss2022 aes method")
	}

	pskRaw, _, err := rawStringStrict(r, "server_psk")
	if err != nil {
		return err
	}
	ssPwRaw, _, err := rawStringStrict(r, "ss_password")
	if err != nil {
		return err
	}
	if pskRaw != "" && ssPwRaw != "" && pskRaw != ssPwRaw {
		return fmt.Errorf("v6core: conflicting shadowtls inner ss2022 key")
	}
	innerKey := pskRaw
	if innerKey == "" {
		innerKey = ssPwRaw
	}
	if innerKey == "" || strings.ContainsAny(innerKey, " \t\r\n\x00") {
		return fmt.Errorf("v6core: invalid shadowtls inner ss2022 key")
	}
	decoded, err := base64.StdEncoding.DecodeString(innerKey)
	if err != nil || len(decoded) != keyLen {
		return fmt.Errorf("v6core: invalid shadowtls inner ss2022 key")
	}
	norm := base64.StdEncoding.EncodeToString(decoded)

	s.Protocol = "shadowtls"
	s.UsersProto = UsersProtoSS2022AES
	s.SS2022Method = method
	s.SS2022KeyLen = keyLen
	s.SS2022ServerB64 = norm
	s.NeedsTLS = false
	s.Network = "tcp"
	s.Args = []string{
		"--proto", "ss2022",
		"--ss-method", method,
		"--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)),
		"--allow-non-loopback",
		"--shadowtls-handshake", handshake,
	}
	s.SecretFiles = []SecretFile{{Flag: "--shadowtls-password-file", Name: "shadowtls.key", Content: []byte(pw)}}
	s.ExtraSecrets = append(s.ExtraSecrets, pw, innerKey)
	return nil
}

func validateShadowTLSHandshake(raw string) (string, error) {
	target := raw
	if target == "" {
		return "", fmt.Errorf("v6core: shadowtls handshake server is required")
	}
	for i := 0; i < len(target); i++ {
		c := target[i]
		if c <= 0x20 || c == 0x7f {
			return "", fmt.Errorf("v6core: invalid shadowtls handshake server")
		}
	}
	if !strings.Contains(target, ":") {
		target += ":443"
	}
	host, portStr, err := net.SplitHostPort(target)
	if err != nil || host == "" || strings.HasPrefix(host, "-") || !isASCIIDigits(portStr) {
		return "", fmt.Errorf("v6core: invalid shadowtls handshake server")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("v6core: invalid shadowtls handshake port")
	}
	if strings.Contains(host, ":") && net.ParseIP(host) == nil {
		return "", fmt.Errorf("v6core: invalid shadowtls handshake server")
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), nil
}

func translatePlainProxy(r map[string]any, s *TranslatedInbound, proto, cliProto string, usersProto UsersProto) error {
	allowed := map[string]bool{
		"network":  true,
		"security": true,
		"tls":      true,
	}
	if err := rejectUnknown(r, allowed); err != nil {
		return err
	}
	if forbiddenMetadata(r, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env") {
		return fmt.Errorf("v6core: certificate fields unsupported")
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "tcp" {
		return fmt.Errorf("v6core: %s network unsupported", proto)
	}
	secRaw, _, err := rawStringStrict(r, "security")
	if err != nil {
		return err
	}
	if sec := strings.ToLower(strings.TrimSpace(secRaw)); sec != "" && sec != "none" {
		return fmt.Errorf("v6core: %s security unsupported", proto)
	}
	if tlsBool, present, err := rawBoolStrict(r, "tls"); err != nil {
		return err
	} else if present && tlsBool {
		return fmt.Errorf("v6core: %s tls unsupported", proto)
	}
	s.Protocol = proto
	s.UsersProto = usersProto
	s.NeedsTLS = false
	s.Network = "tcp"
	s.Args = []string{
		"--proto", cliProto,
		"--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)),
		"--allow-non-loopback",
	}
	return nil
}
