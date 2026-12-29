package v6core

import (
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
)

func translateTUIC(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"network": true, "congestion_control": true, "udp_timeout": true, "zero_rtt": true, "auth_timeout": true, "heartbeat": true, "alpn": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "udp" {
		return fmt.Errorf("v6core: tuic network unsupported")
	}
	if b, present, err := rawBoolStrict(r, "zero_rtt"); err != nil {
		return err
	} else if present && b {
		return fmt.Errorf("v6core: zero rtt unsupported")
	}
	if hasNonEmpty(r, "auth_timeout") || hasNonEmpty(r, "heartbeat") {
		return fmt.Errorf("v6core: tuic timeout field unsupported")
	}
	ccRaw, _, err := rawStringStrict(r, "congestion_control")
	if err != nil {
		return err
	}
	cc := strings.ToLower(strings.TrimSpace(ccRaw))
	if cc == "" {
		cc = "bbr"
	}
	if cc == "new_reno" {
		cc = "newreno"
	}
	if cc != "bbr" && cc != "cubic" && cc != "newreno" {
		return fmt.Errorf("v6core: unsupported congestion control")
	}
	alpn := "h3"
	if value, present := r["alpn"]; present && value != nil {
		var text string
		emptyArray := false
		switch x := value.(type) {
		case string:
			text = strings.TrimSpace(x)
		case []string:
			if len(x) > 1 {
				return fmt.Errorf("v6core: tuic alpn must contain one value")
			}
			if len(x) == 1 {
				text = strings.TrimSpace(x[0])
			} else {
				emptyArray = true
			}
		case []any:
			if len(x) > 1 {
				return fmt.Errorf("v6core: tuic alpn must contain one value")
			}
			if len(x) == 1 {
				item, ok := x[0].(string)
				if !ok {
					return fmt.Errorf("v6core: tuic alpn must be a string")
				}
				text = strings.TrimSpace(item)
			} else {
				emptyArray = true
			}
		default:
			return fmt.Errorf("v6core: tuic alpn must be a string or single-element array")
		}
		if text != "" {
			alpn = text
		} else if _, isString := value.(string); isString || !emptyArray {
			return fmt.Errorf("v6core: tuic alpn must be non-empty")
		}
	}
	c, e := requireCert(r)
	if e != nil {
		return e
	}
	s.Protocol = "tuic"
	s.UsersProto = UsersProtoTUIC
	s.NeedsTLS = true
	s.Network = "udp"
	s.Cert = c
	s.Args = []string{"--proto", "quic-tuic-v1", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback", "--quic-cc", cc, "--alpn", alpn}
	if n, present, err := rawDurationSecondsStrict(r, "udp_timeout", 1, 3600); err != nil {
		return err
	} else if present {
		s.Args = append(s.Args, "--idle-timeout-s", strconv.Itoa(n))
	}
	return nil
}
func translateFless(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"security": true, "wire_version": true, "network": true, "server_port": true, "carrier": true, "dest": true, "server_names": true, "private_key": true, "short_ids": true, "topology": true, "scope": true, "additional_listeners": true, "relay": true, "xver": true, "max_time_diff": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	if forbiddenMetadata(r, "cert_mode", "cert_path", "key_path", "cert_pem", "key_pem", "cert_identifier", "cert_challenge", "dns_provider", "dns_env") {
		return fmt.Errorf("v6core: certificate fields unsupported")
	}
	secRaw, _, err := rawStringStrict(r, "security")
	if err != nil {
		return err
	}
	if strings.ToLower(strings.TrimSpace(secRaw)) != "reality" {
		return fmt.Errorf("v6core: fless requires reality")
	}
	if n, present, err := rawIntStrict(r, "wire_version"); err != nil || !present || n != 1 {
		return fmt.Errorf("v6core: unsupported fless wire version")
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "tcp" {
		return fmt.Errorf("v6core: fless network unsupported")
	}
	if n, present, err := rawIntStrict(r, "server_port"); err != nil || !present || n != 443 {
		return fmt.Errorf("v6core: fless requires port 443")
	}
	carrierRaw, _, err := rawStringStrict(r, "carrier")
	if err != nil {
		return err
	}
	carrier := strings.ToLower(strings.TrimSpace(carrierRaw))
	if carrier != "ftps" && carrier != "webdav" && carrier != "direct" {
		return fmt.Errorf("v6core: unsupported fless carrier")
	}
	if relayRaw, _, err := rawStringStrict(r, "relay"); err != nil {
		return err
	} else if strings.TrimSpace(relayRaw) != "" {
		return fmt.Errorf("v6core: fless relay unsupported")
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
		b, err := hex.DecodeString(ids[0])
		if err != nil || len(b) < 1 || len(b) > 8 {
			return fmt.Errorf("v6core: invalid short id")
		}
	}
	if n, present, err := rawIntStrict(r, "xver"); err != nil {
		return err
	} else if present && n != 0 {
		return fmt.Errorf("v6core: xver unsupported")
	}
	s.Protocol = "fless"
	s.UsersProto = UsersProtoFless
	s.RealityDest = dest
	s.Network = "tcp"
	s.Args = []string{"--fless", "--listen", net.JoinHostPort(s.ListenIP, "443"), "--allow-non-loopback", "--fless-carrier", carrier, "--reality-sni", names[0], "--reality-fallback", dest}
	if len(ids) > 0 {
		s.Args = append(s.Args, "--reality-short-id", ids[0])
	}
	topRaw, _, err := rawStringStrict(r, "topology")
	if err != nil {
		return err
	}
	top := strings.ToLower(strings.TrimSpace(topRaw))
	if top != "" && top != "standard" && top != "asymmetric" {
		return fmt.Errorf("v6core: unsupported fless topology")
	}
	if top == "" || top == "standard" {
		if scopeRaw, _, err := rawStringStrict(r, "scope"); err != nil {
			return err
		} else if strings.TrimSpace(scopeRaw) != "" || hasNonEmpty(r, "additional_listeners") {
			return fmt.Errorf("v6core: scope and additional listeners require asymmetric topology")
		}
	}
	if top == "asymmetric" {
		if s.ListenIP == "0.0.0.0" {
			return fmt.Errorf("v6core: asymmetric fless requires an explicit listen IPv4 address")
		}
		scope, _, err := rawStringStrict(r, "scope")
		if err != nil {
			return err
		}
		decoded, err := hex.DecodeString(scope)
		if err != nil || len(decoded) != 16 || allZero(decoded) {
			return fmt.Errorf("v6core: invalid fless scope")
		}
		ls, err := flessAdditionalListeners(r["additional_listeners"])
		if err != nil || len(ls) < 1 || len(ls) > 3 {
			return fmt.Errorf("v6core: invalid additional listeners")
		}
		s.Args = append(s.Args, "--fless-asymmetric", "--fless-scope", scope)
		seen := map[string]bool{s.ListenIP: true}
		for _, entry := range ls {
			for key := range entry {
				if key != "listen" && key != "carrier" && key != "dest" && key != "server_names" && key != "private_key" && key != "short_ids" {
					return fmt.Errorf("v6core: unsupported additional listener field %q", key)
				}
			}
			listenRaw, _, err := rawStringStrict(entry, "listen")
			if err != nil {
				return err
			}
			address, err := flessListenerAddress(listenRaw)
			if err != nil {
				return err
			}
			if seen[address] {
				return fmt.Errorf("v6core: duplicate fless listener %s", address)
			}
			seen[address] = true
			entryCarrierRaw, _, err := rawStringStrict(entry, "carrier")
			if err != nil {
				return err
			}
			entryCarrier := strings.ToLower(strings.TrimSpace(entryCarrierRaw))
			if entryCarrier != "ftps" && entryCarrier != "webdav" && entryCarrier != "direct" {
				return fmt.Errorf("v6core: unsupported fless carrier")
			}
			if value, ok := entry["dest"]; ok && !equalFlessField(value, dest) {
				return fmt.Errorf("v6core: additional listener dest does not match main REALITY")
			}
			if value, ok := entry["server_names"]; ok && !equalFlessField(value, r["server_names"]) {
				return fmt.Errorf("v6core: additional listener server_names does not match main REALITY")
			}
			if value, ok := entry["private_key"]; ok && !equalFlessField(value, r["private_key"]) {
				return fmt.Errorf("v6core: additional listener private_key does not match main REALITY")
			}
			if value, ok := entry["short_ids"]; ok && !equalFlessField(value, r["short_ids"]) {
				return fmt.Errorf("v6core: additional listener short_ids does not match main REALITY")
			}
			s.Args = append(s.Args, "--fless-listen", net.JoinHostPort(address, "443"), "--fless-carrier", entryCarrier)
		}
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
func translateTrojan(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"network": true, "security": true, "tls": true, "fallback": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "tcp" {
		return fmt.Errorf("v6core: trojan network unsupported")
	}
	if fb, _, err := rawStringStrict(r, "fallback"); err != nil {
		return err
	} else if strings.TrimSpace(fb) != "" {
		return fmt.Errorf("v6core: trojan fallback unsupported")
	}
	secRaw, _, err := rawStringStrict(r, "security")
	if err != nil {
		return err
	}
	sec := strings.ToLower(strings.TrimSpace(secRaw))
	if sec != "" && sec != "none" && sec != "tls" {
		return fmt.Errorf("v6core: trojan security unsupported")
	}
	b, present, err := rawBoolStrict(r, "tls")
	if err != nil {
		return err
	}
	if present && !b {
		return fmt.Errorf("v6core: trojan requires tls")
	}
	if !present && sec != "tls" {
		return fmt.Errorf("v6core: trojan requires tls")
	}
	c, e := requireCert(r)
	if e != nil {
		return e
	}
	s.Protocol = "trojan"
	s.UsersProto = UsersProtoTrojan
	s.NeedsTLS = true
	s.Cert = c
	s.Network = "tcp"
	s.Args = []string{"--tls13-mode", "trojan", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback"}
	return nil
}
func translateFraw(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"wire_version": true, "mode": true, "tls": true, "network": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	if n, present, err := rawIntStrict(r, "wire_version"); err != nil || !present || n != 1 {
		return fmt.Errorf("v6core: unsupported fraw wire version")
	}
	modeRaw, _, err := rawStringStrict(r, "mode")
	if err != nil {
		return err
	}
	if strings.ToLower(strings.TrimSpace(modeRaw)) != "datachannel" {
		return fmt.Errorf("v6core: unsupported fraw mode")
	}
	if b, ok := rawBool(r, "tls"); !ok || !b {
		return fmt.Errorf("v6core: fraw tls is required")
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "tcp" {
		return fmt.Errorf("v6core: fraw network unsupported")
	}
	c, e := requireCert(r)
	if e != nil {
		return e
	}
	s.Protocol = "fraw"
	s.UsersProto = UsersProtoFraw
	s.NeedsTLS = true
	s.Cert = c
	s.Args = []string{"--proto", "fraw", "--fraw-mode", "datachannel", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback"}
	return nil
}
func translateNaive(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"network": true, "tls": true, "security": true, "fallback": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "tcp" {
		return fmt.Errorf("v6core: naive network unsupported")
	}
	if b, ok := rawBool(r, "tls"); !ok || !b {
		return fmt.Errorf("v6core: naive tls is required")
	}
	secRaw, _, err := rawStringStrict(r, "security")
	if err != nil {
		return err
	}
	sec := strings.ToLower(strings.TrimSpace(secRaw))
	if sec != "" && sec != "none" {
		return fmt.Errorf("v6core: naive security unsupported")
	}
	if fb, _, err := rawStringStrict(r, "fallback"); err != nil {
		return err
	} else if strings.TrimSpace(fb) != "" {
		return fmt.Errorf("v6core: naive fallback unsupported")
	}
	c, e := requireCert(r)
	if e != nil {
		return e
	}
	s.Protocol = "naive"
	s.UsersProto = UsersProtoNaive
	s.NeedsTLS = true
	s.Cert = c
	s.Args = []string{"--proto", "naive", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback"}
	return nil
}
func translateMieru(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"transport": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	tRaw, _, err := rawStringStrict(r, "transport")
	if err != nil {
		return err
	}
	t := strings.ToLower(strings.TrimSpace(tRaw))
	if t != "" && t != "tcp" && t != "udp" {
		return fmt.Errorf("v6core: mieru transport unsupported")
	}
	if t == "" {
		t = "tcp"
	}
	s.Protocol = "mieru"
	s.UsersProto = UsersProtoMieru
	s.Network = t
	s.Args = []string{"--proto", "mieru", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback"}
	if t == "udp" {
		s.Args = append(s.Args, "--mieru-udp")
	}
	return nil
}

func translateTsubasa(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{"network": true, "obfs": true, "fec": true, "upstream": true, "dns": true}
	if e := rejectUnknown(r, allowed); e != nil {
		return e
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if netName := strings.ToLower(strings.TrimSpace(netRaw)); netName != "" && netName != "udp" {
		return fmt.Errorf("v6core: tsubasa network unsupported")
	}
	obfsRaw, _, err := rawStringStrict(r, "obfs")
	if err != nil {
		return err
	}
	obfs := strings.ToLower(strings.TrimSpace(obfsRaw))
	if obfs != "" && obfs != "none" && obfs != "plain" && obfs != "tls" {
		return fmt.Errorf("v6core: unsupported tsubasa obfs %q", obfs)
	}
	fec, _, err := rawBoolStrict(r, "fec")
	if err != nil {
		return err
	}
	upstreamRaw, _, err := rawStringStrict(r, "upstream")
	if err != nil {
		return err
	}
	upstream := strings.TrimSpace(upstreamRaw)
	if upstream != "" {
		host, portStr, splitErr := net.SplitHostPort(upstream)
		if splitErr != nil || strings.TrimSpace(host) == "" || strings.ContainsAny(host, " \t\r\n") || !isASCIIDigits(portStr) {
			return fmt.Errorf("v6core: invalid tsubasa upstream")
		}
		if p, convErr := strconv.Atoi(portStr); convErr != nil || p < 1 || p > 65535 {
			return fmt.Errorf("v6core: invalid tsubasa upstream")
		}
	}
	dnsRaw, _, err := rawStringStrict(r, "dns")
	if err != nil {
		return err
	}
	dns := strings.TrimSpace(dnsRaw)
	if dns != "" {
		host, portStr, splitErr := net.SplitHostPort(dns)
		if splitErr != nil || net.ParseIP(host) == nil || !isASCIIDigits(portStr) {
			return fmt.Errorf("v6core: invalid tsubasa dns")
		}
		if p, convErr := strconv.Atoi(portStr); convErr != nil || p < 1 || p > 65535 {
			return fmt.Errorf("v6core: invalid tsubasa dns")
		}
	}
	s.Protocol = "tsubasa"
	s.UsersProto = UsersProtoTsubasa
	s.NeedsTLS = false
	s.Network = "udp"
	s.Args = []string{"--proto", "tsubasa", "--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)), "--allow-non-loopback"}
	if upstream != "" {
		s.Args = append(s.Args, "--tsubasa-upstream", upstream)
	}
	if obfs != "" {
		s.Args = append(s.Args, "--tsubasa-obfs", obfs)
	}
	if fec {
		s.Args = append(s.Args, "--tsubasa-fec")
	}
	if dns != "" {
		s.Args = append(s.Args, "--dns", dns)
	}
	return nil
}
