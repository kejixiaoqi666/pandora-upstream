package v6core

import (
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

func translateOneRoute(targetRaw string, matcher map[string]any, defined map[string]bool) (string, error) {
	target := strings.TrimSpace(targetRaw)
	if hasRoutingBadByte(targetRaw, false) || !isValidRoutingIdent(target) {
		return "", fmt.Errorf("v6core: invalid route outbound")
	}
	if target != "direct" && target != "block" && !defined[target] {
		return "", fmt.Errorf("v6core: unknown route outbound %q", target)
	}
	var b strings.Builder
	b.WriteString("rule\t" + target)
	for _, k := range slices.Sorted(maps.Keys(matcher)) {
		csv, err := normalizeMatcherEntry(k, matcher[k])
		if err != nil {
			return "", err
		}
		b.WriteString("\t" + k + "=" + csv)
	}
	return b.String(), nil
}

const (
	matcherDomain = iota + 1
	matcherDomainSuffix
	matcherDomainKeyword
	matcherCIDR
	matcherPort
	matcherToken
	matcherAppProto
)

var matcherKinds = map[string]int{
	"domain": matcherDomain, "domains": matcherDomain,
	"domain_suffix": matcherDomainSuffix, "domain_suffixes": matcherDomainSuffix,
	"domain_keyword": matcherDomainKeyword, "domain_keywords": matcherDomainKeyword,
	"ip_cidr": matcherCIDR, "ip": matcherCIDR, "ip_cidrs": matcherCIDR,
	"source_ip_cidr": matcherCIDR, "source": matcherCIDR, "source_cidrs": matcherCIDR,
	"port": matcherPort, "ports": matcherPort, "source_port": matcherPort, "source_ports": matcherPort,
	"network": matcherToken, "networks": matcherToken, "protocol": matcherToken, "protocols": matcherToken,
	"app_protocol": matcherAppProto,
}

func normalizeMatcherEntry(key string, val any) (string, error) {
	kind, ok := matcherKinds[key]
	if !ok {
		return "", fmt.Errorf("v6core: unsupported route matcher %q", key)
	}
	items, err := extractMatcherItems(key, val, kind == matcherPort)
	if err != nil || len(items) == 0 {
		return "", fmt.Errorf("v6core: invalid matcher value for %q", key)
	}
	norm := make([]string, 0, len(items))
	for _, raw := range items {
		item, err := validateMatcherItem(key, raw, kind)
		if err != nil {
			return "", err
		}
		norm = append(norm, item)
	}
	return strings.Join(norm, ","), nil
}

func extractMatcherItems(key string, val any, allowInt bool) ([]string, error) {
	invalid := fmt.Errorf("v6core: invalid matcher value for %q", key)
	if val == nil {
		return nil, invalid
	}
	parseOne := func(x any) (string, error) {
		if s, ok := x.(string); ok {
			return s, nil
		}
		if allowInt {
			if n, _, err := rawIntStrict(map[string]any{"v": x}, "v"); err == nil {
				return strconv.Itoa(n), nil
			}
		}
		return "", invalid
	}
	switch x := val.(type) {
	case []string:
		if x != nil {
			return x, nil
		}
	case []any:
		if x != nil {
			out := make([]string, len(x))
			for i, elem := range x {
				s, err := parseOne(elem)
				if err != nil {
					return nil, err
				}
				out[i] = s
			}
			return out, nil
		}
	default:
		s, err := parseOne(val)
		if err != nil {
			return nil, err
		}
		return []string{s}, nil
	}
	return nil, invalid
}

func validateMatcherItem(key, raw string, kind int) (string, error) {
	invalid := fmt.Errorf("v6core: invalid matcher element for %q", key)
	if hasRoutingBadByte(raw, false) || strings.ContainsAny(raw, ",=") {
		return "", invalid
	}
	s := strings.TrimSpace(raw)
	if s == "" || hasRoutingBadByte(s, true) {
		return "", invalid
	}
	switch kind {
	case matcherDomain:
		if low := strings.TrimRight(strings.ToLower(s), "."); low != "" {
			return low, nil
		}
		return "", invalid
	case matcherDomainSuffix:
		if low := strings.TrimRight(strings.TrimPrefix(strings.ToLower(s), "."), "."); low != "" {
			return low, nil
		}
		return "", invalid
	case matcherDomainKeyword, matcherToken:
		return strings.ToLower(s), nil
	case matcherAppProto:
		low := strings.ToLower(s)
		if low == "tls" || low == "http" || low == "quic" || low == "bittorrent" {
			return low, nil
		}
		return "", fmt.Errorf("v6core: unsupported app_protocol %q", low)
	case matcherCIDR:
		if validateStrictRouteCIDR(s) != nil {
			return "", fmt.Errorf("v6core: invalid cidr in matcher %q", key)
		}
		return s, nil
	case matcherPort:
		if validateStrictRoutePort(s) != nil {
			return "", fmt.Errorf("v6core: invalid port in matcher %q", key)
		}
		return s, nil
	default:
		return "", fmt.Errorf("v6core: unsupported route matcher %q", key)
	}
}

func validateStrictRouteCIDR(s string) error {
	if strings.ContainsRune(s, '%') {
		return fmt.Errorf("zone disallowed")
	}
	ipPart, bitsPart, hasSlash := strings.Cut(s, "/")
	addr, err := netip.ParseAddr(ipPart)
	if err != nil || addr.Zone() != "" {
		return fmt.Errorf("bad ip")
	}
	if !hasSlash {
		return nil
	}
	if bitsPart == "" || (len(bitsPart) > 1 && bitsPart[0] == '0') || !isASCIIDigits(bitsPart) {
		return fmt.Errorf("bad prefix bits")
	}
	if bits, err := strconv.Atoi(bitsPart); err != nil || (addr.Is4() && bits > 32) || (addr.Is6() && bits > 128) {
		return fmt.Errorf("bad prefix bits")
	}
	return nil
}

func validateStrictRoutePort(s string) error {
	parseU16 := func(p string) (int, error) {
		if p = strings.TrimSpace(p); !isASCIIDigits(p) {
			return 0, fmt.Errorf("bad port")
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 65535 {
			return 0, fmt.Errorf("bad port")
		}
		return n, nil
	}
	loStr, hiStr, isRange := strings.Cut(s, "-")
	if !isRange {
		_, err := parseU16(loStr)
		return err
	}
	lo, err := parseU16(loStr)
	if err != nil || strings.ContainsRune(hiStr, '-') {
		return fmt.Errorf("bad port range")
	}
	if hi, err := parseU16(hiStr); err != nil || lo > hi {
		return fmt.Errorf("bad port range")
	}
	return nil
}
