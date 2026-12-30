package v6core

import (
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/aegispanel/nodeagent/core"
)

type redactor struct {
	mu      sync.RWMutex
	secrets []string
}

var uuidPattern = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
var bearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[^\s,;]+`)
var assignmentPattern = regexp.MustCompile(`(?i)(?:password|token|psk|key|secret|obfs)=([^\s,;]+)`)
var hexKeyPattern = regexp.MustCompile(`(?i)\b[0-9a-f]{64}\b`)
var base64KeyPattern = regexp.MustCompile(`[A-Za-z0-9+/_-]+={0,2}`)
var bracketIPv6Pattern = regexp.MustCompile(`\[([0-9a-fA-F:.]+(?:%[A-Za-z0-9_.-]+)?)\](?::([0-9]{1,5}))?`)
var bareIPv6Pattern = regexp.MustCompile(`[0-9a-fA-F]*:[0-9a-fA-F:.]*(?:%[A-Za-z0-9_.-]+)?`)
var ipv4Pattern = regexp.MustCompile(`(?:[0-9]{1,3}\.){3}[0-9]{1,3}(?::[0-9]{1,5})?`)

// redactBase64Candidate 屏蔽 24 字符 Base64 AES-128 PSK 及 43/44 字符 32 字节 Base64/Base64URL 密钥，
// 避免 RE2 的 \b 在 '='、'-'、'_' 边界失效导致填充符或 URL-safe 密钥漏脱敏。
func redactBase64Candidate(tok string) string {
	eq := strings.Count(tok, "=")
	switch len(tok) {
	case 24:
		if eq == 2 && strings.HasSuffix(tok, "==") {
			return "<redacted>"
		}
	case 43:
		if eq == 0 {
			return "<redacted>"
		}
	case 44:
		if eq == 1 && strings.HasSuffix(tok, "=") {
			return "<redacted>"
		}
	}
	return tok
}

func isASCIIAlphaNumOrUnderscore(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isBareIPv6WordChar(b byte) bool {
	return isASCIIAlphaNumOrUnderscore(b) || b == '-'
}

func hasMaskedSuffix(rest string, suffix string) bool {
	if !strings.HasPrefix(rest, suffix) {
		return false
	}
	if len(rest) == len(suffix) {
		return true
	}
	next := rest[len(suffix)]
	return !isASCIIDigit(next) && next != '.'
}

func maskNonLoopbackIP(ip netip.Addr) (string, bool) {
	unmapped := ip.Unmap()
	if !unmapped.IsValid() || unmapped.IsLoopback() {
		return "", false
	}
	return core.MaskIP(unmapped), true
}

func parseBareIPv6Slice(s string) (offset int, ip netip.Addr, ok bool) {
	if strings.Count(s, ":") < 2 {
		return 0, netip.Addr{}, false
	}
	if parsed, err := netip.ParseAddr(s); err == nil && parsed.Is6() {
		return 0, parsed, true
	}
	// 处理键名或冒号前缀粘连（例如 peer:2001:db8::1 被匹配为 e:2001:db8::1 或 :2001:db8::1）。
	if firstColon := strings.IndexByte(s, ':'); firstColon >= 0 && firstColon+1 < len(s) {
		sub := s[firstColon+1:]
		if strings.Count(sub, ":") >= 2 {
			if parsed, err := netip.ParseAddr(sub); err == nil && parsed.Is6() {
				return firstColon + 1, parsed, true
			}
		}
	}
	return 0, netip.Addr{}, false
}

func parseBareIPv6Candidate(cand string, nextIsWord bool) (trimStart int, trimEnd int, ip netip.Addr, ok bool) {
	if strings.Count(cand, ":") < 2 {
		return 0, 0, netip.Addr{}, false
	}
	trimmedEnd := len(cand)
	// 处理紧跟冒号分隔符的情况（例如 2001:db8::1:err），仅剥离结尾单个 ':'，绝不截断 '::'。
	if len(cand) >= 2 && cand[len(cand)-1] == ':' && cand[len(cand)-2] != ':' {
		trimmedEnd = len(cand) - 1
	}
	base := cand[:trimmedEnd]
	// 仅在尾部不是未结束单词字符时尝试完整解析，确保 2001:db8:abcd:ef01::cafe 不拆尾巴，
	// 而 2001:db8:abcd:ef01::9:error / :expired / :eof 会从尾部冒号回退并保留原始后缀。
	if !nextIsWord {
		if off, parsed, valid := parseBareIPv6Slice(base); valid {
			return off, trimmedEnd, parsed, true
		}
		// 处理 IPv4-mapped 形式后误接端口（如 ::ffff:203.0.113.42:443）。
		if strings.Contains(base, ".") {
			if lastColon := strings.LastIndexByte(base, ':'); lastColon > 0 && lastColon+1 < len(base) {
				portStr := base[lastColon+1:]
				if port, err := strconv.Atoi(portStr); err == nil && port >= 1 && port <= 65535 {
					if off, parsed, valid := parseBareIPv6Slice(base[:lastColon]); valid {
						return off, trimmedEnd, parsed, true
					}
				}
			}
		}
	}
	// 尾部单词未结束或整段 ParseAddr 失败时，从最后一个 ':' 逐步向前回退截取合法 IPv6 前缀。
	for pos := trimmedEnd; pos > 0; {
		lastColon := strings.LastIndexByte(cand[:pos], ':')
		if lastColon <= 0 {
			break
		}
		if off, parsed, valid := parseBareIPv6Slice(cand[:lastColon]); valid {
			return off, lastColon, parsed, true
		}
		// 处理 fe80::error 等双冒号后紧跟非 hex 后缀：保留双冒号作为前缀边界避免漏脱敏。
		if cand[lastColon-1] == ':' {
			if off, parsed, valid := parseBareIPv6Slice(cand[:lastColon+1]); valid {
				return off, lastColon + 1, parsed, true
			}
		}
		pos = lastColon
	}
	return 0, 0, netip.Addr{}, false
}

// redactIPs 按与 core.MaskIP / kernel/base.MaskRemoteAddr 相同的粒度脱敏客户端 IP：
// IPv4 截为 /24、IPv6 截为 /48 并丢弃端口；保留 loopback（127.0.0.0/8、::1）、字段名及 0.1.0 等版本号。
func redactIPs(text string) string {
	// 1. 先处理带方括号的 IPv6（含可选端口），避免裸 IPv6 或 IPv4 规则破坏边界。
	text = bracketIPv6Pattern.ReplaceAllStringFunc(text, func(m string) string {
		sub := bracketIPv6Pattern.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		if len(sub) >= 3 && sub[2] != "" {
			if port, err := strconv.Atoi(sub[2]); err != nil || port < 1 || port > 65535 {
				return m
			}
		}
		ip, err := netip.ParseAddr(sub[1])
		if err != nil || !ip.Is6() {
			return m
		}
		masked, changed := maskNonLoopbackIP(ip)
		if !changed {
			return m
		}
		return masked
	})

	// 2. 处理裸 IPv6（含 IPv4-mapped 如 ::ffff:203.0.113.9 与可选 zone），防止后续 IPv4 规则截残。
	if matches := bareIPv6Pattern.FindAllStringIndex(text, -1); len(matches) > 0 {
		var b strings.Builder
		b.Grow(len(text))
		last := 0
		for _, loc := range matches {
			start, end := loc[0], loc[1]
			cand := text[start:end]
			nextIsWord := end < len(text) && isBareIPv6WordChar(text[end])
			trimStart, trimEnd, ip, ok := parseBareIPv6Candidate(cand, nextIsWord)
			if !ok {
				continue
			}
			absStart := start + trimStart
			absEnd := start + trimEnd
			masked, changed := maskNonLoopbackIP(ip)
			if !changed {
				continue
			}
			// 若已是脱敏后的标准 /48 或 /24（IPv4-mapped）网段，保持幂等不重复追加后缀。
			if strings.HasSuffix(masked, "/48") && hasMaskedSuffix(text[absEnd:], "/48") && absStart < absEnd {
				if p, err := ip.Unmap().WithZone("").Prefix(48); err == nil && p.Addr() == ip.Unmap().WithZone("") {
					continue
				}
			}
			b.WriteString(text[last:absStart])
			b.WriteString(masked)
			// 双冒号边界直接贴着后缀单词（如 2001:db8::error / ::timeout）时补回 ':' 分隔符；
			// 若原文已有 ':'（如 2001:db8:::error）则不重复写入。
			if strings.HasSuffix(text[absStart:absEnd], "::") && absEnd < len(text) && isBareIPv6WordChar(text[absEnd]) {
				b.WriteByte(':')
			}
			last = absEnd
		}
		if last > 0 {
			b.WriteString(text[last:])
			text = b.String()
		}
	}

	// 3. 处理 IPv4（含可选端口），排除四段式版本号与多段数字串。
	if matches := ipv4Pattern.FindAllStringIndex(text, -1); len(matches) > 0 {
		var b strings.Builder
		b.Grow(len(text))
		last := 0
		for _, loc := range matches {
			start, end := loc[0], loc[1]
			if start > 0 {
				prev := text[start-1]
				if isASCIIDigit(prev) || prev == '.' {
					continue
				}
				if (prev == 'v' || prev == 'V') && (start == 1 || !isASCIIAlphaNumOrUnderscore(text[start-2])) {
					continue
				}
			}
			cand := text[start:end]
			ipStr := cand
			absEnd := end
			hasPort := false
			if colon := strings.IndexByte(cand, ':'); colon >= 0 {
				portStr := cand[colon+1:]
				if port, err := strconv.Atoi(portStr); err == nil && port >= 1 && port <= 65535 {
					ipStr = cand[:colon]
					hasPort = true
				} else {
					ipStr = cand[:colon]
					absEnd = start + colon
				}
			}
			if absEnd < len(text) {
				next := text[absEnd]
				if isASCIIDigit(next) || next == '.' || (!hasPort && isASCIIAlpha(next)) {
					continue
				}
			}
			ip, err := netip.ParseAddr(ipStr)
			if err != nil || !ip.Is4() {
				continue
			}
			masked, changed := maskNonLoopbackIP(ip)
			if !changed {
				continue
			}
			if !hasPort && hasMaskedSuffix(text[absEnd:], "/24") {
				if p, err := ip.Prefix(24); err == nil && p.Addr() == ip {
					continue
				}
			}
			b.WriteString(text[last:start])
			b.WriteString(masked)
			last = absEnd
		}
		if last > 0 {
			b.WriteString(text[last:])
			text = b.String()
		}
	}

	return text
}

func NewRedactor() Redactor { return &redactor{} }
func (r *redactor) SetSecrets(secrets []string) {
	clean := make([]string, 0, len(secrets))
	seen := map[string]bool{}
	for _, s := range secrets {
		if s != "" && !seen[s] {
			seen[s] = true
			clean = append(clean, s)
		}
	}
	sort.Slice(clean, func(i, j int) bool { return len(clean[i]) > len(clean[j]) })
	r.mu.Lock()
	r.secrets = clean
	r.mu.Unlock()
}
func (r *redactor) Redact(text string) string {
	r.mu.RLock()
	ss := append([]string(nil), r.secrets...)
	r.mu.RUnlock()
	for _, s := range ss {
		text = strings.ReplaceAll(text, s, "<redacted>")
	}
	text = uuidPattern.ReplaceAllString(text, "<redacted>")
	text = bearerPattern.ReplaceAllString(text, "Bearer <redacted>")
	text = assignmentPattern.ReplaceAllString(text, "<redacted>=<redacted>")
	text = hexKeyPattern.ReplaceAllString(text, "<redacted>")
	text = base64KeyPattern.ReplaceAllStringFunc(text, redactBase64Candidate)
	text = redactIPs(text)
	return text
}
