package service

import (
	"context"
	"net/netip"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// TraceRules 由 security 经 app 适配实现：把一个来源 IP 加进防御名单（kind 恒为 ip）。
// 名单的校验、审计与快照刷新都在 security 里，identity 只负责把「显示」令牌换成明文。
type TraceRules interface {
	AddIPRule(ctx context.Context, in TraceRuleInput) (existing bool, err error)
	// IsOwnIP 报告地址是不是自家服务器或标成「自己的机器」的网段；拦截前用，统计不受影响。
	IsOwnIP(ctx context.Context, ip netip.Addr) (bool, error)
}

// TraceRuleInput 是加名单的一行：IP 已是明文；Action 是 deny / allow，Scope 是 subscription / site / all。
type TraceRuleInput struct {
	IP, Action, Scope, Note, Reason string
	// ExpiresMinutes 多少分钟后失效；0 = 永久
	ExpiresMinutes int
}

// UseTraceRules 只在启动装配时调用（不并发安全）。
func (s *Service) UseTraceRules(r TraceRules) { s.traceRules = r }

// TraceRuleRequest 是溯源页「加入名单」的请求：Token 是行上「显示」令牌，明文 IP 不经前端。
type TraceRuleRequest struct {
	Token, Action, Scope, Note, Reason string
	ExpiresMinutes                     int
}

// TraceRuleResult 说明这条是新加的还是名单里本来就有。
type TraceRuleResult struct {
	Existing bool
}

// TraceAddRule 解开令牌里的来源 IP 并加进名单。拦截不能落在本机、内网、链路本地等不会是真实访客的地址上；
// 放行不设这个限制。不返回明文、不写「查看明文」审计（名单写入自己的审计里有这个值）。
func (s *Service) TraceAddRule(ctx context.Context, req TraceRuleRequest) (TraceRuleResult, error) {
	p, err := principal(ctx)
	if err != nil {
		return TraceRuleResult{}, err
	}
	if s.traceRules == nil {
		return TraceRuleResult{}, errs.Wrap(errs.Internal, errNotWired)
	}
	sealer, err := s.keys.Sealer()
	if err != nil {
		return TraceRuleResult{}, err
	}
	ip, ok := openTraceToken(sealer, p.UserID, req.Token, s.now())
	if !ok {
		return TraceRuleResult{}, errTraceTokenInvalid()
	}
	if strings.TrimSpace(req.Action) == "deny" {
		if a, perr := netip.ParseAddr(ip); perr == nil {
			a = a.Unmap()
			if !publicSource(a) {
				return TraceRuleResult{}, errs.Invalid(map[string]string{"action": "这是本机或内网地址，不是真实访客，不能拦截"})
			}
			// 自家机器可能被别人借用，所以只统计、不手动拦；读失败按拦不成处理（宁可不拦）
			own, oerr := s.traceRules.IsOwnIP(ctx, a)
			if oerr != nil {
				return TraceRuleResult{}, oerr
			}
			if own {
				return TraceRuleResult{}, errs.Invalid(map[string]string{"action": "这是自家服务器的地址，不拦截（只统计）"})
			}
		}
	}
	existing, err := s.traceRules.AddIPRule(ctx, TraceRuleInput{
		IP: ip, Action: req.Action, Scope: req.Scope, Note: req.Note, Reason: req.Reason, ExpiresMinutes: req.ExpiresMinutes,
	})
	if err != nil {
		return TraceRuleResult{}, err
	}
	return TraceRuleResult{Existing: existing}, nil
}

// publicSource 报告地址是不是可能的真实公网访客：回环、内网、链路本地、未指定、组播都不是。
func publicSource(a netip.Addr) bool {
	return a.IsValid() && !a.IsLoopback() && !a.IsPrivate() && !a.IsLinkLocalUnicast() && !a.IsUnspecified() && !a.IsMulticast()
}
