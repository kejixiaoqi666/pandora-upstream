package service

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// Rule 是名单的一条。
type Rule struct {
	ID        uuid.UUID
	Kind      string
	Action    string
	Scope     string
	Value     string
	Note      string
	CreatedAt time.Time
	// ExpiresAt 为空是永久；Source 是 manual（后台手加）或 auto（自动临时封禁）
	ExpiresAt *time.Time
	Source    string
}

func ruleFrom(r model.Rule) Rule {
	return Rule{ID: r.ID, Kind: r.Kind, Action: r.Action, Scope: r.Scope, Value: r.Value, Note: r.Note, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt, Source: r.Source}
}

// RuleFilter 是名单列表的筛选。
type RuleFilter struct {
	Kind, Action, Scope, Q string
	Limit, Offset          int
}

// ListRules 分页列名单。
func (s *Service) ListRules(ctx context.Context, f RuleFilter) ([]Rule, int64, error) {
	rows, total, err := s.repo.ListRules(ctx, repo.RuleFilter{Kind: f.Kind, Action: f.Action, Scope: f.Scope, Q: strings.TrimSpace(f.Q), Limit: f.Limit, Offset: f.Offset})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Rule, 0, len(rows))
	for _, r := range rows {
		out = append(out, ruleFrom(r))
	}
	return out, total, nil
}

// AddRulesInput 是批量加名单：同一类型、动作、范围，多行值。Reason 选填（≤200 字），写进审计。
type AddRulesInput struct {
	Kind, Action, Scope, Note, Reason string
	Values                            []string
	// ExpiresMinutes：多少分钟后自动失效；0 = 永久
	ExpiresMinutes int
}

// 手加名单的有效期上限：一年
const maxRuleMinutes = 525600

// AddRulesResult 是加名单的结果：新增几条、已存在跳过几条、写错了的值（原样回给界面）。
type AddRulesResult struct {
	Added, Existing int
	Invalid         []string
}

const (
	maxRulesPerRequest = 1000
	// 名单里的网段不能比这更宽：一条 0.0.0.0/0 就能把所有人（含后台登录）一起拦或放
	minRuleBitsV4 = 16
	minRuleBitsV6 = 32
	// 审计里最多逐条记这么多个值，超出只记总数
	auditValuesMax = 100
)

// ruleTooWide 报告一条已规整的 IP 值是不是宽到不能进名单（单个地址不算）。
func ruleTooWide(v string) bool {
	p, err := netip.ParsePrefix(v)
	if err != nil {
		return false
	}
	if p.Addr().Is4() {
		return p.Bits() < minRuleBitsV4
	}
	return p.Bits() < minRuleBitsV6
}

// ruleCovers 报告一条已规整的 IP 值（地址或网段）是否包含 ip。
func ruleCovers(v string, ip netip.Addr) bool {
	if p, err := netip.ParsePrefix(v); err == nil {
		return p.Contains(ip)
	}
	a, err := netip.ParseAddr(v)
	return err == nil && a == ip
}

// auditValue 是名单值写进审计的形式：令牌只记哈希前 12 位，其余原样（IP、网段、UA 不是秘密）。
func auditValue(kind, v string) string {
	if kind == KindToken && len(v) > 12 {
		return v[:12]
	}
	return v
}

// AddRules 批量加名单并刷新快照。
func (s *Service) AddRules(ctx context.Context, in AddRulesInput) (AddRulesResult, error) {
	fields := map[string]string{}
	if in.Kind != KindIP && in.Kind != KindUA && in.Kind != KindToken {
		fields["kind"] = "类型不对"
	}
	if in.Action != ActionDeny && in.Action != ActionAllow {
		fields["action"] = "动作不对"
	}
	if in.Scope != ScopeSubscription && in.Scope != ScopeSite && in.Scope != ScopeAll {
		fields["scope"] = "范围不对"
	}
	if len([]rune(in.Note)) > 200 {
		fields["note"] = "备注最多 200 个字"
	}
	if len(in.Values) == 0 || len(in.Values) > maxRulesPerRequest {
		fields["values"] = "一次填 1 到 1000 条"
	}
	if in.ExpiresMinutes < 0 || in.ExpiresMinutes > maxRuleMinutes {
		fields["expires_minutes"] = "填 0 到 525600 分钟（一年），0 表示永久"
	}
	reason, rerr := requireReason(in.Reason)
	if rerr != nil {
		fields["reason"] = rerr.Fields["reason"]
	}
	if len(fields) > 0 {
		return AddRulesResult{}, errs.Invalid(fields)
	}
	var expires *time.Time
	if in.ExpiresMinutes > 0 {
		t := s.clock().Add(time.Duration(in.ExpiresMinutes) * time.Minute)
		expires = &t
	}
	var creator *uuid.UUID
	if p, ok := authn.From(ctx); ok {
		id := p.UserID
		creator = &id
	}
	self, _ := netip.ParseAddr(reqmeta.From(ctx).IP)
	self = self.Unmap()
	seen := map[string]bool{}
	rows := make([]model.Rule, 0, len(in.Values))
	var res AddRulesResult
	for _, raw := range in.Values {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		v, ok := NormalizeRuleValue(in.Kind, raw)
		if !ok {
			res.Invalid = append(res.Invalid, strings.TrimSpace(raw))
			continue
		}
		if in.Kind == KindIP {
			if ruleTooWide(v) {
				return AddRulesResult{}, errs.Invalid(map[string]string{"values": "网段太宽（" + v + "）：IPv4 不能比 /16 宽，IPv6 不能比 /32 宽"})
			}
			if in.Action == ActionDeny && self.IsValid() && ruleCovers(v, self) {
				return AddRulesResult{}, errs.Invalid(map[string]string{"values": "这条拦截规则（" + v + "）包含你当前的来源地址，会把你自己拦在外面"})
			}
		}
		if seen[v] {
			continue
		}
		seen[v] = true
		rows = append(rows, model.Rule{Kind: in.Kind, Action: in.Action, Scope: in.Scope, Value: v, Note: strings.TrimSpace(in.Note), CreatedBy: creator, ExpiresAt: expires, Source: RuleSourceManual})
	}
	if len(res.Invalid) > 0 && len(rows) == 0 {
		return res, errs.Invalid(map[string]string{"values": "没有一条能识别：IP 写单个地址或网段，UA 至少 2 个字符，令牌写原文或 64 位哈希"})
	}
	values := make([]string, 0, min(len(rows), auditValuesMax))
	for _, r := range rows[:min(len(rows), auditValuesMax)] {
		values = append(values, auditValue(r.Kind, r.Value))
	}
	// 名单与审计同一个事务：审计写不进去，名单也不落库；快照等提交后再换
	if err := s.inTx(ctx, func(ctx context.Context) error {
		added, err := s.repo.InsertRules(ctx, rows)
		if err != nil {
			return err
		}
		res.Added = int(added)
		res.Existing = len(rows) - res.Added
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionRuleAdd, ResourceType: "guard_rule", Data: map[string]any{
			"kind": in.Kind, "action": in.Action, "scope": in.Scope, "added": res.Added, "existing": res.Existing, "invalid": len(res.Invalid),
			"values": values, "values_total": len(rows), "reason": reason, "expires_minutes": in.ExpiresMinutes,
		}})
	}); err != nil {
		return AddRulesResult{}, err
	}
	if err := s.Reload(ctx); err != nil {
		return AddRulesResult{}, err
	}
	if in.Action == ActionDeny && res.Added > 0 {
		s.noteRulesAdded(ctx, in, values, len(rows), res.Added)
	}
	return res, nil
}

// noteRulesAdded 在拦截名单新增条目后提醒管理员：名单是共用的，多人管后台时别人加的也要知道。
// 不带管理员填的理由：理由是自由文本、不脱敏（可能贴了订阅链接、令牌、后台路径作证据），告警会外发到管理员群；理由与操作人只留在审计里。
// 告警失败只记日志，不影响名单本身。
func (s *Service) noteRulesAdded(ctx context.Context, in AddRulesInput, values []string, total, added int) {
	if s.alerter == nil {
		return
	}
	var kind string
	switch in.Kind {
	case KindIP:
		kind = "IP"
	case KindUA:
		kind = "UA"
	case KindToken:
		kind = "订阅链接"
	}
	where := map[string]string{ScopeSubscription: "订阅拉取", ScopeSite: "网站入口", ScopeAll: "订阅与网站"}[in.Scope]
	shown := values[:min(len(values), 5)]
	list := strings.Join(shown, "、")
	if total > len(shown) {
		list += " 等 " + strconv.Itoa(total) + " 条"
	}
	detail := "新增 " + strconv.Itoa(added) + " 条" + kind + "拦截（" + where + "）：" + list
	if in.ExpiresMinutes > 0 {
		detail += "；" + strconv.Itoa(in.ExpiresMinutes) + " 分钟后到期"
	}
	a := Alert{
		Key:      "guard-ruleadd:" + strconv.FormatInt(s.clock().UnixNano(), 10),
		Title:    "拦截名单新增了来源",
		Server:   "订阅防御",
		Detail:   detail,
		Advice:   "理由与操作人见审计。到「安全 › 名单」核对；加错了直接删掉那一条。",
		Severity: AlertInfo,
	}
	if in.Kind == KindIP && len(values) == 1 {
		a.Trace = "ip=" + values[0]
	}
	s.send(ctx, a)
}

// DeleteRule 删一条名单并刷新快照；reason 选填，审计里留下被删的值。
func (s *Service) DeleteRule(ctx context.Context, id uuid.UUID, reason string) error {
	reason, rerr := requireReason(reason)
	if rerr != nil {
		return rerr
	}
	if err := s.inTx(ctx, func(ctx context.Context) error {
		row, ok, err := s.repo.DeleteRule(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionRuleDelete, ResourceType: "guard_rule", ResourceID: &row.ID, Data: map[string]any{
			"kind": row.Kind, "action": row.Action, "scope": row.Scope, "value": auditValue(row.Kind, row.Value), "reason": reason, "source": row.Source,
		}})
	}); err != nil {
		return err
	}
	return s.Reload(ctx)
}
