package route

import "strings"

// MatchAudit 与 Match 是同一次匹配：返回出站标签与首条命中规则的审计编号；那条规则不审计、
// 或没有规则命中（走 final）时编号为 0。排在审计规则前面的规则先命中了，就不算命中审计规则。
// 没有审计规则的表（绝大多数）直接走 Match，不多过一遍、不多分配。
func (e *Engine) MatchAudit(m Meta) (string, int64) {
	if !e.hasAudit {
		return e.Match(m), 0
	}
	domain := strings.ToLower(strings.TrimSuffix(m.Domain, "."))
	ips := targetIPs{domain: domain, resolve: m.ResolveIP} // 与 Match 同：IP 类规则对域名目标按需解析
	for i := range e.rules {
		if e.rules[i].match(&m, domain, &ips) {
			return e.rules[i].OutboundTag, e.rules[i].Audit
		}
	}
	return e.final, 0
}
