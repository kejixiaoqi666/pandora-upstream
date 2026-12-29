package v6core

import (
	"regexp"
	"sort"
	"strings"
	"sync"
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
	return text
}
