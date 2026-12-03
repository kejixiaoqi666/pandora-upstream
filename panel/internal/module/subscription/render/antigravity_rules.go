package render

// 预置分流组 Antigravity（rule_groups.go 的 Preset = PresetAntigravity）改不了的部分：组名常量、sing-box 的分条顺序与通配兜底。
// 可编辑规则的缺省内容在 settings（settings/service/subscription_rule_groups.go）。

const antigravityGroup = "Antigravity"

// antigravityDomainRegex 是 sing-box 的 domain_regex 与 Clash Meta 的 DOMAIN-REGEX 里与通配 *cloudcode*.googleapis.com 对应的写法。
const antigravityDomainRegex = `(^|\.)[^.]*cloudcode[^.]*\.googleapis\.com$`

// antigravitySingboxFieldOrder 是 sing-box 里这一组按字段分条的先后（关键字在前，与原来写死时的输出一致）。
var antigravitySingboxFieldOrder = []string{"domain_keyword", "domain", "domain_suffix", "ip_cidr"}

// antigravityTrailingRules 是排在组规则后面的兜底（用户给的新增接口），三种方言写同一个范围：googleapis.com 下名字带 cloudcode 的域名。
// Surge 写通配 DOMAIN-WILDCARD；Clash Meta 写 DOMAIN-REGEX（与 sing-box 同一个正则）：Clash Verge Rev 等用的内核不认 DOMAIN-WILDCARD，
// 整份配置报 unsupported rule type；也不能换成 DOMAIN-KEYWORD,cloudcode，那会把 cloudcode.cn 之类排在国内直连之前收进组里。
func antigravityTrailingRules(f Format, target string, add func(string)) {
	switch f {
	case FormatSurge:
		add("DOMAIN-WILDCARD,*cloudcode*.googleapis.com," + target)
	case FormatClash:
		add("DOMAIN-REGEX," + antigravityDomainRegex + "," + target)
	}
}
