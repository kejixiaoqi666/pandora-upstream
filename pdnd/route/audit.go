package route

import "strings"

// AuditOf 返回这条连接首条命中规则的审计编号；那条规则不审计、或没有规则命中（走 final）时返回 0。
// 「首条命中」与 Match 同一口径：排在审计规则前面的规则先命中了，就不算命中审计规则。
// 没有审计规则的表（绝大多数）直接返回，不再过一遍规则表。
func (e *Engine) AuditOf(m Meta) int64 {
	if !e.hasAudit {
		return 0
	}
	domain := strings.ToLower(strings.TrimSuffix(m.Domain, "."))
	for i := range e.rules {
		if e.rules[i].match(m, domain) {
			return e.rules[i].Audit
		}
	}
	return 0
}
