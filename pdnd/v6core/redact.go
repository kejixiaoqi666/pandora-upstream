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

var uuidPattern = regexp.MustCompile("(?i)\\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\\b")
var bearerPattern = regexp.MustCompile("(?i)\\bBearer\\s+[^\\s,;]+")
var assignmentPattern = regexp.MustCompile("(?i)(?:password|token|psk)=([^\\s,;]+)")
var base64KeyPattern = regexp.MustCompile("\\b[A-Za-z0-9+/]{43}={0,1}\\b")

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
	text = base64KeyPattern.ReplaceAllString(text, "<redacted>")
	return text
}
