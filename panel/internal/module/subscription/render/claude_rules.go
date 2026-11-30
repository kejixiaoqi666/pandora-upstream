package render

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

// claudeTrailingRules 是排在组规则后面的：Clash Meta 用 anthropic 的 geosite 兜底（只用这一个用户授权的分类）。
func claudeTrailingRules(f Format, target string, add func(string)) {
	if f == FormatClash {
		add("GEOSITE,anthropic," + target)
	}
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
