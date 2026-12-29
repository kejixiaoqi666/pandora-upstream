package v6core

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

func translateJuicity(r map[string]any, s *TranslatedInbound) error {
	allowed := map[string]bool{
		"network":            true,
		"congestion_control": true,
		"udp_timeout":        true,
		"alpn":               true,
	}
	if err := rejectUnknown(r, allowed); err != nil {
		return err
	}
	netRaw, _, err := rawStringStrict(r, "network")
	if err != nil {
		return err
	}
	if n := strings.ToLower(strings.TrimSpace(netRaw)); n != "" && n != "udp" {
		return fmt.Errorf("v6core: juicity network unsupported")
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
	alpn, err := extractSingleALPN(r, "juicity", "h3")
	if err != nil {
		return err
	}
	c, err := requireCert(r)
	if err != nil {
		return err
	}
	s.Protocol = "juicity"
	s.UsersProto = UsersProtoTUIC
	s.NeedsTLS = true
	s.Network = "udp"
	s.Cert = c
	s.Args = []string{
		"--proto", "juicity",
		"--listen", net.JoinHostPort(s.ListenIP, strconv.Itoa(s.Port)),
		"--allow-non-loopback",
		"--quic-cc", cc,
		"--alpn", alpn,
	}
	if n, present, err := rawDurationSecondsStrict(r, "udp_timeout", 1, 3600); err != nil {
		return err
	} else if present {
		s.Args = append(s.Args, "--idle-timeout-s", strconv.Itoa(n))
	}
	return nil
}

func extractSingleALPN(r map[string]any, proto, def string) (string, error) {
	alpn := def
	value, present := r["alpn"]
	if !present || value == nil {
		return alpn, nil
	}
	var text string
	emptyArray := false
	switch x := value.(type) {
	case string:
		text = strings.TrimSpace(x)
	case []string:
		if len(x) > 1 {
			return "", fmt.Errorf("v6core: %s alpn must contain one value", proto)
		}
		if len(x) == 1 {
			text = strings.TrimSpace(x[0])
		} else {
			emptyArray = true
		}
	case []any:
		if len(x) > 1 {
			return "", fmt.Errorf("v6core: %s alpn must contain one value", proto)
		}
		if len(x) == 1 {
			item, ok := x[0].(string)
			if !ok {
				return "", fmt.Errorf("v6core: %s alpn must be a string", proto)
			}
			text = strings.TrimSpace(item)
		} else {
			emptyArray = true
		}
	default:
		return "", fmt.Errorf("v6core: %s alpn must be a string or single-element array", proto)
	}
	if text != "" {
		if err := validateOptionalSNI(text); err != nil {
			return "", fmt.Errorf("v6core: invalid %s alpn", proto)
		}
		return text, nil
	}
	if _, isString := value.(string); isString || !emptyArray {
		return "", fmt.Errorf("v6core: %s alpn must be non-empty", proto)
	}
	return alpn, nil
}

func extractVLESSGRPCParams(r map[string]any) (service, host string, err error) {
	svcA, _, err := rawStringStrict(r, "grpc_service_name")
	if err != nil {
		return "", "", err
	}
	svcB, _, err := rawStringStrict(r, "service_name")
	if err != nil {
		return "", "", err
	}
	svcA = strings.Trim(strings.TrimSpace(svcA), "/")
	svcB = strings.Trim(strings.TrimSpace(svcB), "/")
	if svcA != "" && svcB != "" && svcA != svcB {
		return "", "", fmt.Errorf("v6core: conflicting vless grpc service name")
	}
	service = svcA
	if service == "" {
		service = svcB
	}
	if service == "" {
		service = "GunService"
	}
	if len(service) > 128 || errValidateToken(service) {
		return "", "", fmt.Errorf("v6core: invalid vless grpc service name")
	}
	host, err = extractOptionalHost(r, "grpc_host", "host", "grpc")
	if err != nil {
		return "", "", err
	}
	return service, host, nil
}

func extractVLESSXHTTPParams(r map[string]any) (pathVal, host, mode string, err error) {
	pA, _, err := rawStringStrict(r, "xhttp_path")
	if err != nil {
		return "", "", "", err
	}
	pB, _, err := rawStringStrict(r, "path")
	if err != nil {
		return "", "", "", err
	}
	if pA != "" && pB != "" && pA != pB {
		return "", "", "", fmt.Errorf("v6core: conflicting vless xhttp path")
	}
	chosenPath := pA
	if chosenPath == "" {
		chosenPath = pB
	}
	if chosenPath == "" {
		pathVal = "/xhttp"
	} else {
		pathVal, err = validateExtraWSPath(chosenPath)
		if err != nil {
			return "", "", "", fmt.Errorf("v6core: invalid vless xhttp path")
		}
	}
	host, err = extractOptionalHost(r, "xhttp_host", "host", "xhttp")
	if err != nil {
		return "", "", "", err
	}
	mA, _, err := rawStringStrict(r, "xhttp_mode")
	if err != nil {
		return "", "", "", err
	}
	mB, _, err := rawStringStrict(r, "mode")
	if err != nil {
		return "", "", "", err
	}
	mA = strings.ToLower(strings.TrimSpace(mA))
	mB = strings.ToLower(strings.TrimSpace(mB))
	if mA != "" && mB != "" && mA != mB {
		return "", "", "", fmt.Errorf("v6core: conflicting vless xhttp mode")
	}
	mode = mA
	if mode == "" {
		mode = mB
	}
	if mode == "" {
		mode = "packet-up"
	}
	if mode != "stream-one" && mode != "stream-up" && mode != "packet-up" {
		return "", "", "", fmt.Errorf("v6core: unsupported vless xhttp mode %q", mode)
	}
	return pathVal, host, mode, nil
}

func extractOptionalHost(r map[string]any, primary, secondary, label string) (string, error) {
	hA, _, err := rawStringStrict(r, primary)
	if err != nil {
		return "", err
	}
	hB, _, err := rawStringStrict(r, secondary)
	if err != nil {
		return "", err
	}
	hA = strings.TrimSpace(hA)
	hB = strings.TrimSpace(hB)
	if hA != "" && hB != "" && hA != hB {
		return "", fmt.Errorf("v6core: conflicting vless %s host", label)
	}
	host := hA
	if host == "" {
		host = hB
	}
	if host != "" {
		if len(host) > 255 || errValidateToken(host) {
			return "", fmt.Errorf("v6core: invalid vless %s host", label)
		}
	}
	return host, nil
}

func errValidateToken(v string) bool {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c <= 0x20 || c == 0x7f || c == '/' || c == '\\' {
			return true
		}
	}
	return false
}
