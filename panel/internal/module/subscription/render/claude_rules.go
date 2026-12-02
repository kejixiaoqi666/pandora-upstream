package render

import "strings"

const (
	claudeGroup         = "Claude"
	claudeDownload      = "downloads.claude.ai"
	claudeBrowserDomain = "claude.com"
)

// 进程名的 * 是前缀通配；WebKit 项是精确名称，不是前缀。
var claudeProcessPatterns = []string{`^Google Chrome.*$`, `^ego.*$`, `^com\.apple\.WebKit\.Networking$`}

type claudeCandidates []string

// 仅在该方言已写出节点后调用。只排除信息节点和标注为香港的出口；链式线路按落地国家判断。Claude 与 Antigravity 组共用这批候选。
func (c *claudeCandidates) consider(n Node) {
	if n.info || strings.ToUpper(strings.TrimSpace(n.CountryCode)) == "HK" {
		return
	}
	*c = append(*c, n.Name)
}

func (c claudeCandidates) textTarget() string {
	if len(c) == 0 {
		return "REJECT"
	}
	return claudeGroup
}

func (c claudeCandidates) yamlGroup() string {
	if len(c) == 0 {
		return ""
	}
	return "\n  - {name: " + claudeGroup + ", type: select, proxies: [" + joinQuoted(c) + "]}"
}

func claudeTextRules(f Format, target string) string {
	prefix := ""
	if f == FormatClash || f == FormatClashPremium || f == FormatStash {
		prefix = "  - "
	}
	var rules []string
	add := func(rule string) { rules = append(rules, prefix+rule) }
	add("DOMAIN," + claudeDownload + ",节点选择")
	switch f {
	case FormatSurge:
		add("AND,((OR,((PROCESS-NAME,Google Chrome*),(PROCESS-NAME,ego*),(PROCESS-NAME,com.apple.WebKit.Networking))),(DOMAIN-SUFFIX," + claudeBrowserDomain + ")),节点选择")
	case FormatClash:
		for _, pattern := range claudeProcessPatterns {
			add("AND,((DOMAIN-SUFFIX," + claudeBrowserDomain + "),(PROCESS-NAME-REGEX," + pattern + ")),节点选择")
		}
	}
	for _, line := range strings.Split(claudeRuleData, "\n") {
		kind, _, _ := strings.Cut(line, ",")
		tail := "," + target
		switch kind {
		case "IP-ASN":
			if f != FormatClash && f != FormatSurge {
				continue
			}
			fallthrough
		case "IP-CIDR", "IP-CIDR6":
			tail += ",no-resolve"
		}
		add(line + tail)
	}
	return strings.Join(rules, "\n")
}

func singboxClaudeRules(proxy string, hasCandidates bool) []map[string]any {
	// process_path_regex 匹配完整路径，只在最后一个分隔符之后匹配进程名。
	// 不能让 Chrome/ego 目录名为其中的其他程序取得例外。
	browser := map[string]any{
		"domain_suffix":      []string{claudeBrowserDomain},
		"process_path_regex": []string{`(^|[/\\])(Google Chrome[^/\\]*|ego[^/\\]*|com\.apple\.WebKit\.Networking)$`},
		"action":             "route", "outbound": proxy,
	}
	rules := []map[string]any{
		{"domain": []string{claudeDownload}, "action": "route", "outbound": proxy},
		browser,
	}
	fields := map[string][]string{}
	for _, line := range strings.Split(claudeRuleData, "\n") {
		kind, value, _ := strings.Cut(line, ",")
		var field string
		switch kind {
		case "DOMAIN":
			field = "domain"
		case "DOMAIN-SUFFIX":
			field = "domain_suffix"
		case "DOMAIN-KEYWORD":
			field = "domain_keyword"
		case "IP-CIDR", "IP-CIDR6":
			field = "ip_cidr"
		default:
			continue // sing-box 没有内联的 ASN 匹配字段。
		}
		fields[field] = append(fields[field], value)
	}
	for _, field := range []string{"domain", "domain_suffix", "domain_keyword", "ip_cidr"} {
		if values := fields[field]; len(values) > 0 {
			rule := map[string]any{field: values, "action": "reject"}
			if hasCandidates {
				rule["action"], rule["outbound"] = "route", claudeGroup
			}
			rules = append(rules, rule)
		}
	}
	return rules
}
