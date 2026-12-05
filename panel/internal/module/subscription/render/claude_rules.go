package render

import "strings"

// 预置分流组 Claude 的特殊规则（rule_groups.go 的 Preset = PresetClaude）：后台改不了，组开着时随组一起写。
// 可编辑规则的缺省内容在 settings（settings/service/subscription_rule_groups.go），与 tools/clashrulesgen 生成的
// claudeRuleData（clash_meta_rules_data.go，golden 渲染用）一致，由 subscription/service 的测试对照 golden 守着。

const (
	claudeGroup         = "Claude"
	claudeDownload      = "downloads.claude.ai"
	claudeBrowserDomain = "claude.com"
)

// 进程名的 * 是前缀通配；WebKit 项是精确名称，不是前缀。
var claudeProcessPatterns = []string{`^Google Chrome.*$`, `^com\.apple\.WebKit\.Networking$`}

// claudeLeadingRules 是排在组规则前面的：下载域名与浏览器里打开的 claude.com 走节点选择，不受组的落地限制。
func claudeLeadingRules(f Format, add func(string)) {
	add("DOMAIN," + claudeDownload + ",节点选择")
	switch f {
	case FormatSurge:
		add("AND,((OR,((PROCESS-NAME,Google Chrome*),(PROCESS-NAME,com.apple.WebKit.Networking))),(DOMAIN-SUFFIX," + claudeBrowserDomain + ")),节点选择")
	case FormatClash:
		for _, pattern := range claudeProcessPatterns {
			add("AND,((DOMAIN-SUFFIX," + claudeBrowserDomain + "),(PROCESS-NAME-REGEX," + pattern + ")),节点选择")
		}
	}
}

// claudeProcessRegex 匹配 Claude 自己的进程：Claude Code CLI（claude）、桌面 App（Claude）与其 Electron 子进程（Claude Helper、Claude Helper (Renderer) 等）。
// 只认进程名整名，不会误收名字里带 claude 的其他程序。
const claudeProcessRegex = `(?i)^claude( helper.*)?$`

// clashMetaTrailingRules 是 Clash Meta 里排在 GEOIP,CN 之后、MATCH 之前的兜底：Claude 进程访问组规则没列到的域名
// （遥测、更新、npm、GitHub raw、对象存储等第三方域名）也走 Claude 组，而不是落到节点选择、可能从被排除的香港出去。
// 第三方域名不进组的域名规则，免得把其他应用访问同一域名的流量也收进组；排在国内直连之后，经国内中转用 Claude Code 的仍然直连。
// 组没有候选（规则指向 REJECT）时不写，Claude 进程的其余流量照旧走节点选择，不会因兜底被整体拒绝。
func (s *ruleGroupSet) clashMetaTrailingRules() string {
	var rules []string
	for i, g := range s.groups {
		if g.Preset == PresetClaude && len(s.cands[i]) > 0 {
			rules = append(rules, "  - PROCESS-NAME-REGEX,"+claudeProcessRegex+","+g.Name)
		}
	}
	return strings.Join(rules, "\n")
}

// singboxClaudeLeadingRules 是 sing-box 里的同一组前置规则。
func singboxClaudeLeadingRules(proxy string) []map[string]any {
	// process_path_regex 匹配完整路径，只在最后一个分隔符之后匹配进程名。
	// 不能让 Chrome 目录名为其中的其他程序取得例外。
	browser := map[string]any{
		"domain_suffix":      []string{claudeBrowserDomain},
		"process_path_regex": []string{`(^|[/\\])(Google Chrome[^/\\]*|com\.apple\.WebKit\.Networking)$`},
		"action":             "route", "outbound": proxy,
	}
	return []map[string]any{
		{"domain": []string{claudeDownload}, "action": "route", "outbound": proxy},
		browser,
	}
}
