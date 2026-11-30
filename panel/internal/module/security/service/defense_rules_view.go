package service

// 后台「规则」页的读数：当前规则包摘要、策略状态（含 enforce 闸门）、规则列表、各节点的规则同步情况。

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/repo"
)

// RulesNode 是一台服务器上报的规则状态。
type RulesNode struct {
	ServerID      string
	Name          string
	ReportedAt    time.Time
	RulesSeq      int64
	RulesActive   int32
	RulesRejected int64
	BreakerTrips  int64
	RuleDrops     int64
	WouldRuleDrop int64
	GreyApplied   int64
	WouldGrey     int64
}

// RulesOverview 是规则页的全部读数。
type RulesOverview struct {
	// SignerReady 为假表示主密钥封存器没装配，规则管理可用但不能签发。
	SignerReady bool
	// Bundle 是最近一次签发的规则包摘要；还没签发过为 nil。Bundle / Signature 字节不在这里返回。
	Bundle      *DefenseBundleInfo
	Policy      DefensePolicy
	IntelLoaded bool
	GateOK      bool
	GateReasons []string
	// Risk 是手动切到强制执行的风险等级（defense_risk.go）；读回放失败按危险。
	Risk    RiskLevel
	Rules   []DefenseRule
	Pending int
	Nodes   []RulesNode
	// Greylist 是外部情报灰名单的策略与来源状态（DEF-602）。
	Greylist GreylistStatus
}

// DefenseRulesOverview 汇总规则页要的读数。
func (s *Service) DefenseRulesOverview(ctx context.Context) (RulesOverview, error) {
	out := RulesOverview{SignerReady: s.sealer != nil}
	if info, ok, err := s.CurrentDefenseBundle(ctx); err != nil {
		return out, err
	} else if ok {
		info.Bundle, info.Signature = nil, nil
		out.Bundle = &info
	}
	var err error
	if out.Policy, err = s.DefensePolicyCN(ctx); err != nil {
		return out, err
	}
	out.IntelLoaded = s.intelLoaded(ctx)
	// 读不到回放按危险、不通过（宁可多确认，不让人以为没风险）
	if rep, gerr := s.DomesticDatacenterReplay(ctx); gerr == nil {
		out.GateOK, out.GateReasons, out.Risk = rep.GateOK, rep.GateReasons, rep.Risk
	} else {
		out.GateReasons, out.Risk = []string{"读取回放数据失败，不能判断风险"}, RiskDanger
	}
	if out.Rules, err = s.ListDefenseRules(ctx); err != nil {
		return out, err
	}
	for _, r := range out.Rules {
		if r.Status == RuleStatusPending {
			out.Pending++
		}
	}
	if out.Greylist, err = s.GreylistStatus(ctx); err != nil {
		return out, err
	}
	rows, err := s.repo.DefenseServers(ctx)
	if err != nil {
		return out, err
	}
	if rows, err = s.withServerNames(ctx, rows); err != nil {
		return out, err
	}
	for _, r := range rows {
		out.Nodes = append(out.Nodes, nodeFromRow(r))
	}
	return out, nil
}

func nodeFromRow(r repo.DefenseServerRow) RulesNode {
	return RulesNode{
		ServerID: r.ServerID.String(), Name: r.ServerName, ReportedAt: r.ReportedAt.UTC(), RulesSeq: r.RulesSeq, RulesActive: r.RulesActive,
		RulesRejected: r.RulesRejected, BreakerTrips: r.BreakerTrips, RuleDrops: r.RuleDrops, WouldRuleDrop: r.WouldRuleDrop,
		GreyApplied: r.GreyApplied, WouldGrey: r.WouldGrey,
	}
}
