package render

import (
	"slices"
	"strings"
)

// antigravityRuleData 是预置 Antigravity 组的缺省规则（与 settings 的缺省一致）。
var antigravityRuleData = []string{
	"DOMAIN-KEYWORD,antigravity",
	"DOMAIN,cloudcode-pa.googleapis.com",
	"DOMAIN,daily-cloudcode-pa.googleapis.com",
	"DOMAIN,aicode.googleapis.com",
	"DOMAIN,cloudaicompanion.googleapis.com",
	"DOMAIN,daily-cloudcode-pa.sandbox.googleapis.com",
	"DOMAIN,autopush-cloudcode-pa.sandbox.googleapis.com",
}

// PresetRuleGroups 是两组预置分流组开着、内容没改时的样子（Claude、Antigravity，排除香港出口），与 11-30 之前写死在
// 渲染器里的一致；golden 按它渲染。settings 的缺省内容（开关之外）与它相同，由 subscription/service 的
// TestRuleGroupDefaultsMatchGolden 对照 golden 守着。
func PresetRuleGroups() []RuleGroup {
	return []RuleGroup{
		{Name: claudeGroup, Rules: strings.Split(claudeRuleData, "\n"), ExcludeCountries: []string{"HK"}, Preset: PresetClaude},
		{Name: antigravityGroup, Rules: slices.Clone(antigravityRuleData), ExcludeCountries: []string{"HK"}, Preset: PresetAntigravity},
	}
}
