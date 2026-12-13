package render

// 分流组（后台「订阅下发 → 分流规则」，settings 键 subscription.rule_groups，用户 11-30 定）：每组是一个手选策略组加一串规则，
// 规则命中时走这个组。组里的候选是本格式实际写出的真实节点里、落地国家不在排除名单上的（信息节点永不进）；
// 一个候选都没有时不写组，规则改指 REJECT（宁可不通，也不经被排除的出口出去，与原来写死的 Claude 组同一口径）。
// 关着的组由调用方直接不传：不写组、不写规则。只有 Clash 系（Meta、Premium、Stash）、Surge、Surfboard 与 sing-box
// 有分流；URI、Shadowrocket、Loon、Quantumult X、SIP008 只有节点，不受影响。
//
// 预置的 Claude、Antigravity 两组除了可编辑的规则（缺省内容由 settings 定，见 settings/service/subscription_rule_groups.go），
// 还有改不了的特殊规则（进程名加域名的浏览器例外、通配等，claude_rules.go、antigravity_rules.go），由 RuleGroup.Preset 带出；
// 两组开着、内容没改时，各格式的输出与原来写死时逐字节相同（golden 用 preset_groups_test.go 的 PresetRuleGroups 渲染）。

import (
	"regexp"
	"slices"
	"strings"
)

// RuleGroup 是订阅里的一个分流组（只读）。
type RuleGroup struct {
	// Name 是策略组名，写进各格式（settings 保存时已校验：不与保留名、别的组重名，没有会破坏写法的字符）
	Name string
	// Rules 是「类型,值」，类型认 DOMAIN、DOMAIN-SUFFIX、DOMAIN-KEYWORD、IP-CIDR、IP-CIDR6、IP-ASN（IP-ASN 只写进
	// Clash Meta 与 Surge，别的格式没有内联写法）；认不出的行跳过
	Rules []string
	// ExcludeCountries 是不进这个组的落地国家代码（大写，与 Node.CountryCode 比）；空表示全部真实节点都进
	ExcludeCountries []string
	// Preset 非空时带上该预置组的特殊规则（PresetClaude、PresetAntigravity）
	Preset string
}

var nextinUA = regexp.MustCompile(`(?i)\bnextin\b`)

// Nextin 首次连接会等 ASN 库下载，超过 10 秒就取消。正文与 ETag 用同一份规则口径，不能改共享快照。
func (r Request) clientRuleGroups() []RuleGroup {
	if r.Format != FormatClash || len(r.RuleGroups) == 0 || !nextinUA.MatchString(r.UA) {
		return r.RuleGroups
	}
	groups := slices.Clone(r.RuleGroups)
	for i, g := range groups {
		groups[i].Rules = slices.DeleteFunc(slices.Clone(g.Rules), func(rule string) bool {
			return strings.HasPrefix(rule, "IP-ASN,")
		})
	}
	return groups
}

// 预置组的标识：带特殊规则的两组。
const (
	PresetClaude      = "claude"
	PresetAntigravity = "antigravity"
)

// ReservedGroupNames 是渲染器自己用的组名与客户端内置的策略名（uniqueNodeNames 与各格式的固定分组），分流组不能叫这些名字
// （不分大小写）。settings 保存时按同一张表校验（subscription_rule_groups.go），两边由 subscription/service 的测试对照。
var ReservedGroupNames = []string{
	"direct", "block", "DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE", "GLOBAL",
	"节点选择", "自动选择", "故障转移", "流媒体", "专属协议",
}

func isReservedGroupName(name string) bool {
	return slices.ContainsFunc(ReservedGroupNames, func(r string) bool { return strings.EqualFold(r, name) })
}

// ruleGroupSet 是一次渲染里各分流组与它们的候选节点名（与 groups 同序）。
type ruleGroupSet struct {
	groups []RuleGroup
	cands  [][]string
}

// newRuleGroupSet 去掉没名字、撞保留名或与前面的组重名的组（写入时已校验，这里只防库里被手工改坏后拖垮整份订阅）。
func newRuleGroupSet(groups []RuleGroup) *ruleGroupSet {
	s := &ruleGroupSet{}
	for _, g := range groups {
		if g.Name == "" || isReservedGroupName(g.Name) || slices.ContainsFunc(s.groups, func(o RuleGroup) bool { return o.Name == g.Name }) {
			continue
		}
		s.groups = append(s.groups, g)
	}
	s.cands = make([][]string, len(s.groups))
	return s
}

// names 是各组的组名（去重名时当保留名用）。
func (s *ruleGroupSet) names() []string {
	out := make([]string, len(s.groups))
	for i, g := range s.groups {
		out[i] = g.Name
	}
	return out
}

// consider 在该格式写出一个节点后调用：信息节点不进任何组，落地国家在某组排除名单上的不进那一组。链式线路按落地国家判断。
func (s *ruleGroupSet) consider(n Node) {
	if n.info {
		return
	}
	cc := strings.ToUpper(strings.TrimSpace(n.CountryCode))
	for i, g := range s.groups {
		if !slices.Contains(g.ExcludeCountries, cc) {
			s.cands[i] = append(s.cands[i], n.Name)
		}
	}
}

// target 是第 i 组规则的去向：有候选时是组名，没有时 REJECT。
func (s *ruleGroupSet) target(i int) string {
	if len(s.cands[i]) == 0 {
		return "REJECT"
	}
	return s.groups[i].Name
}

// yamlGroups 是 Clash 系 proxy-groups 里追加的各组（每组前带换行）；没有候选的组不写。
func (s *ruleGroupSet) yamlGroups() string {
	var b strings.Builder
	for i, g := range s.groups {
		if len(s.cands[i]) > 0 {
			b.WriteString("\n  - {name: " + g.Name + ", type: select, proxies: [" + joinQuoted(s.cands[i]) + "]}")
		}
	}
	return b.String()
}

// lineGroups 是 Surfboard、Surge 的 [Proxy Group] 里追加的各组（每组前带换行）；没有候选的组不写。
func (s *ruleGroupSet) lineGroups() string {
	var b strings.Builder
	for i, g := range s.groups {
		if len(s.cands[i]) > 0 {
			b.WriteString("\n" + g.Name + " = select, " + strings.Join(s.cands[i], ", "))
		}
	}
	return b.String()
}

// singboxGroups 是 sing-box 的各组 selector 出站；没有候选的组不写。
func (s *ruleGroupSet) singboxGroups() []map[string]any {
	var out []map[string]any
	for i, g := range s.groups {
		if len(s.cands[i]) > 0 {
			out = append(out, map[string]any{"type": "selector", "tag": g.Name, "outbounds": slices.Clone(s.cands[i])})
		}
	}
	return out
}

// textRules 是文本格式（Clash 系、Surge、Surfboard）里各组的规则，按组的顺序，行间换行、末尾不带换行；没有组时为空串。
func (s *ruleGroupSet) textRules(f Format) string {
	parts := make([]string, 0, len(s.groups))
	for i, g := range s.groups {
		if r := groupTextRules(f, g, s.target(i)); r != "" {
			parts = append(parts, r)
		}
	}
	return strings.Join(parts, "\n")
}

// groupTextRules 是一组的规则：预置组的前置特殊规则 → 可编辑的规则 → 预置组的后置特殊规则。
func groupTextRules(f Format, g RuleGroup, target string) string {
	prefix := ""
	if f == FormatClash || f == FormatClashPremium || f == FormatStash {
		prefix = "  - "
	}
	var rules []string
	add := func(rule string) { rules = append(rules, prefix+rule) }
	if g.Preset == PresetClaude {
		claudeLeadingRules(f, add)
	}
	for _, line := range g.Rules {
		kind, _, _ := strings.Cut(line, ",")
		tail := "," + target
		switch kind {
		case "DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD":
		case "IP-ASN":
			if f != FormatClash && f != FormatSurge {
				continue
			}
			tail += ",no-resolve"
		case "IP-CIDR", "IP-CIDR6":
			tail += ",no-resolve"
		default:
			continue
		}
		add(line + tail)
	}
	if g.Preset == PresetAntigravity {
		antigravityTrailingRules(f, target, add)
	}
	return strings.Join(rules, "\n")
}

// singboxFieldOrder 是 sing-box 里一组规则按匹配字段分成几条的先后（每个字段一条，字段内保持原顺序）。
var singboxFieldOrder = []string{"domain", "domain_suffix", "domain_keyword", "ip_cidr"}

// singboxRuleField 把规则类型映射到 sing-box 的匹配字段；sing-box 没有内联的 ASN 匹配，IP-ASN 不写。
func singboxRuleField(kind string) string {
	switch kind {
	case "DOMAIN":
		return "domain"
	case "DOMAIN-SUFFIX":
		return "domain_suffix"
	case "DOMAIN-KEYWORD":
		return "domain_keyword"
	case "IP-CIDR", "IP-CIDR6":
		return "ip_cidr"
	}
	return ""
}

// singboxRules 是 sing-box 路由里各组的规则。proxy 是默认出站（节点选择，或没有节点时的 direct），预置组的特殊规则走它；
// 组里的规则有候选时路由到组，没有时 reject。
func (s *ruleGroupSet) singboxRules(proxy string) []map[string]any {
	var rules []map[string]any
	for i, g := range s.groups {
		if g.Preset == PresetClaude {
			rules = append(rules, singboxClaudeLeadingRules(proxy)...)
		}
		fields := map[string][]string{}
		for _, line := range g.Rules {
			kind, value, _ := strings.Cut(line, ",")
			if field := singboxRuleField(kind); field != "" {
				fields[field] = append(fields[field], value)
			}
		}
		order := singboxFieldOrder
		if g.Preset == PresetAntigravity {
			order = antigravitySingboxFieldOrder
		}
		match := func(field string, values []string) map[string]any {
			rule := map[string]any{field: values, "action": "reject"}
			if len(s.cands[i]) > 0 {
				rule["action"], rule["outbound"] = "route", g.Name
			}
			return rule
		}
		for _, field := range order {
			if values := fields[field]; len(values) > 0 {
				rules = append(rules, match(field, values))
			}
		}
		if g.Preset == PresetAntigravity {
			rules = append(rules, match("domain_regex", []string{antigravityDomainRegex}))
		}
	}
	return rules
}
