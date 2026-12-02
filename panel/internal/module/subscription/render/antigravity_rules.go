package render

import "strings"

const antigravityGroup = "Antigravity"

var antigravityRuleData = []string{
	"DOMAIN-KEYWORD,antigravity",
	"DOMAIN,cloudcode-pa.googleapis.com",
	"DOMAIN,daily-cloudcode-pa.googleapis.com",
	"DOMAIN,aicode.googleapis.com",
	"DOMAIN,cloudaicompanion.googleapis.com",
	"DOMAIN,daily-cloudcode-pa.sandbox.googleapis.com",
	"DOMAIN,autopush-cloudcode-pa.sandbox.googleapis.com",
}

func antigravityTarget(hasCandidates bool) string {
	if !hasCandidates {
		return "REJECT"
	}
	return antigravityGroup
}

func antigravityYAMLGroup(candidates []string) string {
	if len(candidates) == 0 {
		return ""
	}
	return "\n  - {name: " + antigravityGroup + ", type: select, proxies: [" + joinQuoted(candidates) + "]}"
}

func antigravityTextRules(f Format, target string) string {
	prefix := ""
	if f == FormatClash || f == FormatClashPremium || f == FormatStash {
		prefix = "  - "
	}
	rules := make([]string, 0, len(antigravityRuleData)+1)
	for _, rule := range antigravityRuleData {
		rules = append(rules, prefix+rule+","+target)
	}
	// 这条是用户给的新增接口兜底；Surge 保留 DOMAIN-WILDCARD，
	// Clash Meta（含部分 Mihomo / Clash Verge Rev 内核）不普遍支持 DOMAIN-WILDCARD，改用 DOMAIN-KEYWORD 兜底。
	switch f {
	case FormatSurge:
		rules = append(rules, prefix+"DOMAIN-WILDCARD,*cloudcode*.googleapis.com,"+target)
	case FormatClash:
		rules = append(rules, prefix+"DOMAIN-KEYWORD,cloudcode,"+target)
	}
	return strings.Join(rules, "\n")
}

func singboxAntigravityRules(hasCandidates bool) []map[string]any {
	fields := map[string][]string{}
	for _, line := range antigravityRuleData {
		kind, value, _ := strings.Cut(line, ",")
		field := map[string]string{"DOMAIN": "domain", "DOMAIN-KEYWORD": "domain_keyword"}[kind]
		if field != "" {
			fields[field] = append(fields[field], value)
		}
	}
	fields["domain_regex"] = []string{`(^|\.)[^.]*cloudcode[^.]*\.googleapis\.com$`}

	rules := make([]map[string]any, 0, len(fields))
	for _, field := range []string{"domain_keyword", "domain", "domain_regex"} {
		rule := map[string]any{field: fields[field], "action": "reject"}
		if hasCandidates {
			rule["action"], rule["outbound"] = "route", antigravityGroup
		}
		rules = append(rules, rule)
	}
	return rules
}
