package handler

import (
	"context"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// SubscriptionRuleGroupsSettings 是订阅分流组（GET/POST v1/settings/subscription/rule-groups）用到的 service 方法。
type SubscriptionRuleGroupsSettings interface {
	SubscriptionRuleGroups(ctx context.Context) ([]service.SubscriptionRuleGroup, error)
	SetSubscriptionRuleGroups(ctx context.Context, groups []service.SubscriptionRuleGroup) error
}

type ruleGroupDTO struct {
	// Preset 是预置组的标识（claude、antigravity），自建的组为空串
	Preset           string   `json:"preset"`
	Name             string   `json:"name"`
	Enabled          bool     `json:"enabled"`
	Rules            []string `json:"rules"`
	ExcludeCountries []string `json:"exclude_countries"`
}

type ruleGroupsResponse struct {
	RuleGroups []ruleGroupDTO `json:"rule_groups"`
}

// setRuleGroupsRequest 是整份替换；rule_groups 必填（空数组表示删光）。
type setRuleGroupsRequest struct {
	RuleGroups *[]ruleGroupDTO `json:"rule_groups"`
}

func ruleGroupsToResponse(gs []service.SubscriptionRuleGroup) ruleGroupsResponse {
	out := make([]ruleGroupDTO, len(gs))
	for i, g := range gs {
		rules, countries := g.Rules, g.ExcludeCountries
		if rules == nil {
			rules = []string{}
		}
		if countries == nil {
			countries = []string{}
		}
		out[i] = ruleGroupDTO{Preset: g.Preset, Name: g.Name, Enabled: g.Enabled, Rules: rules, ExcludeCountries: countries}
	}
	return ruleGroupsResponse{RuleGroups: out}
}

func (h *Handler) getRuleGroups(c *gin.Context) {
	gs, err := h.svc.SubscriptionRuleGroups(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, ruleGroupsToResponse(gs))
}

func (h *Handler) setRuleGroups(c *gin.Context) {
	ctx := c.Request.Context()
	var req setRuleGroupsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if req.RuleGroups == nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"rule_groups": "缺少分流组列表"}))
		return
	}
	groups := make([]service.SubscriptionRuleGroup, len(*req.RuleGroups))
	for i, g := range *req.RuleGroups {
		groups[i] = service.SubscriptionRuleGroup{Preset: g.Preset, Name: g.Name, Enabled: g.Enabled, Rules: g.Rules, ExcludeCountries: g.ExcludeCountries}
	}
	if err := h.svc.SetSubscriptionRuleGroups(ctx, groups); err != nil {
		httpx.Fail(c, err)
		return
	}
	gs, err := h.svc.SubscriptionRuleGroups(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, ruleGroupsToResponse(gs))
}
