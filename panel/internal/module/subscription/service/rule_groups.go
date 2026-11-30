package service

// 订阅分流组（settings 键 subscription.rule_groups）换成渲染层的形状：只留开着的组，预置标识照搬。
// 渲染层按 Request.RuleGroups 写组与规则（subscription/render/rule_groups.go）；关着的组在任何格式里都不出现。

import (
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

// renderRuleGroups 挑出开着的组；一组都没开时返回 nil。
func renderRuleGroups(gs []settingssvc.SubscriptionRuleGroup) []render.RuleGroup {
	var out []render.RuleGroup
	for _, g := range gs {
		if !g.Enabled {
			continue
		}
		out = append(out, render.RuleGroup{Name: g.Name, Rules: g.Rules, ExcludeCountries: g.ExcludeCountries, Preset: g.Preset})
	}
	return out
}
