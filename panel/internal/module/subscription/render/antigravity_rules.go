package render

// 预置分流组 Antigravity（rule_groups.go 的 Preset = PresetAntigravity）改不了的部分：组名常量、sing-box 的分条顺序与通配兜底。
// 可编辑规则的缺省内容在 settings（settings/service/subscription_rule_groups.go）。

const antigravityGroup = "Antigravity"

// antigravityDomainRegex 是 sing-box 里与通配 *cloudcode*.googleapis.com 对应的写法。
const antigravityDomainRegex = `(^|\.)[^.]*cloudcode[^.]*\.googleapis\.com$`

// antigravitySingboxFieldOrder 是 sing-box 里这一组按字段分条的先后（关键字在前，与原来写死时的输出一致）。
var antigravitySingboxFieldOrder = []string{"domain_keyword", "domain", "domain_suffix", "ip_cidr"}

// antigravityTrailingRules 是排在组规则后面的通配兜底（用户给的新增接口）；只在已确认支持 DOMAIN-WILDCARD 的方言输出。
func antigravityTrailingRules(f Format, target string, add func(string)) {
	if f == FormatClash || f == FormatSurge {
		add("DOMAIN-WILDCARD,*cloudcode*.googleapis.com," + target)
	}
}
