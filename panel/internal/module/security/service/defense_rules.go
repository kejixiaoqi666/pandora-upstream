package service

// 显式规则的增、确认、撤销、列表，以及策略预置的开关（DEF-405/406）。
// 每次改动：校验 → 事务里写库 + 审计 → 提交后重新编译并签发规则包（失败只记日志，定时任务会重试，规则本身已经落库）。
// 任何会进规则包的前缀都不能与豁免重叠；L5 只能由人建立或确认。

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// DefenseRuleInput 是手工建规则的内容。
type DefenseRuleInput struct {
	Prefix string
	Level  int
	TTL    time.Duration
	// Permanent 只对 L5：不到期，TTL 忽略。
	Permanent bool
	Note      string
}

// parseRulePrefix 接受 CIDR 或单个地址，返回规整后的前缀；太宽、不是公网地址报错。
func parseRulePrefix(raw string) (netip.Prefix, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return netip.Prefix{}, "必填：来源地址或网段（如 203.0.113.9 或 203.0.113.0/24）"
	}
	var p netip.Prefix
	if strings.Contains(raw, "/") {
		var err error
		if p, err = netip.ParsePrefix(raw); err != nil {
			return netip.Prefix{}, "不是合法的网段"
		}
	} else {
		a, err := netip.ParseAddr(raw)
		if err != nil {
			return netip.Prefix{}, "不是合法的地址或网段"
		}
		bits := a.BitLen()
		if a.Is6() && !a.Is4In6() {
			bits = 64 // 单个 IPv6 地址按 /64（与来源键同口径）
		}
		p = netip.PrefixFrom(a, bits)
	}
	a, bits := p.Addr().Unmap().WithZone(""), p.Bits()
	if p.Addr().Is4In6() {
		if bits -= 96; bits < 0 {
			return netip.Prefix{}, "不是合法的网段"
		}
	}
	p = netip.PrefixFrom(a, bits).Masked()
	switch {
	case a.Is4() && bits < ruleV4MinBits:
		return netip.Prefix{}, "IPv4 网段不能比 /16 更宽；整段机房请用策略"
	case a.Is6() && bits < ruleV6MinBits:
		return netip.Prefix{}, "IPv6 网段不能比 /32 更宽"
	}
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return netip.Prefix{}, "只能封公网地址"
	}
	return p, ""
}

func actorID(ctx context.Context) *uuid.UUID {
	if p, ok := authn.From(ctx); ok {
		id := p.UserID
		return &id
	}
	return nil
}

// publishQuietly 在改动提交之后重新编译并签发；失败只记日志（规则已经落库，定时任务会重试）。
func (s *Service) publishQuietly(ctx context.Context) {
	if _, err := s.PublishDefenseRules(ctx); err != nil {
		plog.From(ctx).Warn("防御规则包签发失败，稍后由定时任务重试", zap.Error(err))
	}
}

// exemptionConflict 检查前缀是否与豁免重叠；重叠返回说明。
func (s *Service) exemptionConflict(ctx context.Context, p netip.Prefix) (string, error) {
	_, dropped, err := s.FilterDenyPrefixes(ctx, []netip.Prefix{p})
	if err != nil {
		return "", err
	}
	if len(dropped) > 0 {
		return dropped[0].Reason, nil
	}
	return "", nil
}

// CreateDefenseRule 手工建一条规则。由管理员手工发起，视为已确认，直接生效。
func (s *Service) CreateDefenseRule(ctx context.Context, in DefenseRuleInput) (DefenseRule, error) {
	fields := map[string]string{}
	p, why := parseRulePrefix(in.Prefix)
	if why != "" {
		fields["prefix"] = why
	}
	if in.Level != DefenseLevelTemp && in.Level != DefenseLevelLong {
		fields["level"] = "级别只能是 4（临时丢弃）或 5（长期封禁）"
	} else if in.Permanent {
		if in.Level != DefenseLevelLong {
			fields["ttl"] = "只有 L5（长期封禁）可以设为永久"
		}
	} else if lo, hi := ttlBounds(in.Level); in.TTL < lo || in.TTL > hi {
		fields["ttl"] = "有效期超出范围：L4 为 1 分钟到 24 小时，L5 为 1 小时到 30 天，或选永久"
	}
	// 原因选填（11-10 起），写了进审计；自动规则的原因由决策引擎给出，不经过这里。
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > defenseRuleNoteMax {
		fields["note"] = "备注最多 200 字"
	}
	if len(fields) > 0 {
		return DefenseRule{}, errs.Invalid(fields)
	}
	by := actorID(ctx)
	now := s.clock().UTC().Truncate(time.Microsecond)
	ttl, exp := in.TTL.Truncate(time.Second), time.Time{}
	if in.Permanent {
		ttl, exp = DefenseLongMaxTTL, DefensePermanentExpiry
	}
	var out DefenseRule
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if _, err := s.repo.ExpireDefenseRules(ctx, now); err != nil {
			return err
		}
		if n, err := s.countLiveRules(ctx, now); err != nil {
			return err
		} else if n >= DefenseRuleMax {
			return errs.Newf(errs.Conflict, fmt.Sprintf("在途规则已达上限 %d 条，请先撤销不需要的", DefenseRuleMax))
		}
		if reason, err := s.exemptionConflict(ctx, p); err != nil {
			return err
		} else if reason != "" {
			return errs.Invalid(map[string]string{"prefix": "与豁免重叠，不能封：" + reason})
		}
		if !in.Permanent {
			exp = now.Add(ttl)
		}
		row := repo.DefenseRuleRow{
			Prefix: p.String(), Level: int16(in.Level), Reason: RuleReasonManual, Origin: RuleOriginManual, Status: RuleStatusActive, //nolint:gosec // 上面已校验级别只能是 4 或 5
			Note: note, Evidence: evidenceJSON(nil), Strikes: 1, TTLSeconds: int32(ttl / time.Second), CreatedBy: by, CreatedAt: now, //nolint:gosec // TTL 最长 30 天，秒数远小于 int32
			ExpiresAt: exp, Permanent: in.Permanent, ActivatedAt: &now, ConfirmedBy: by, ConfirmedAt: &now,
		}
		id, ok, err := s.repo.InsertDefenseRule(ctx, row)
		if err != nil {
			return err
		}
		if !ok {
			return errs.Newf(errs.Conflict, "这个网段已经有一条同级别的在途规则")
		}
		row.ID = id
		out, _ = ruleFromRow(row)
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefenseRuleCreate, ResourceType: "node_defense_rule",
			Data: map[string]any{"rule_id": id, "prefix": row.Prefix, "level": in.Level, "ttl_seconds": row.TTLSeconds, "permanent": in.Permanent, "note": note},
		})
	})
	if err != nil {
		return DefenseRule{}, err
	}
	s.publishQuietly(ctx)
	return out, nil
}

func (s *Service) countLiveRules(ctx context.Context, now time.Time) (int, error) {
	rows, err := s.repo.ListDefenseRules(ctx, now, 0)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if r.Status == RuleStatusPending || r.Status == RuleStatusActive {
			n++
		}
	}
	return n, nil
}

// ConfirmDefenseRule 确认一条自动提议的规则（L5 必须经过这一步才生效）。ttl 为 0 用提议里的有效期，否则按级别界限校验。
// note 是人工确认的原因，必填并进审计：长期封禁是会影响真实用户的操作，事后要说得清是谁、为什么放行。
func (s *Service) ConfirmDefenseRule(ctx context.Context, id int64, ttl time.Duration, note string) (DefenseRule, error) {
	reason, err := requireDefenseReason("确认", note)
	if err != nil {
		return DefenseRule{}, err
	}
	by := actorID(ctx)
	now := s.clock().UTC().Truncate(time.Microsecond)
	var out DefenseRule
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		row, ok, err := s.repo.GetDefenseRule(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		if row.Status != RuleStatusPending || !row.ExpiresAt.After(now) {
			return errs.Newf(errs.Conflict, "这条提议已经处理过或已过期")
		}
		use := time.Duration(row.TTLSeconds) * time.Second
		if ttl != 0 {
			if lo, hi := ttlBounds(int(row.Level)); ttl < lo || ttl > hi {
				return errs.Invalid(map[string]string{"ttl": "有效期超出该级别允许的范围"})
			}
			use = ttl.Truncate(time.Second)
		}
		p, err := netip.ParsePrefix(row.Prefix)
		if err != nil {
			return errs.New(errs.Internal)
		}
		if reason, err := s.exemptionConflict(ctx, p); err != nil {
			return err
		} else if reason != "" {
			return errs.Newf(errs.Conflict, "该前缀现在与豁免重叠，不能封："+reason)
		}
		okAct, err := s.repo.ActivateDefenseRule(ctx, id, by, now, int32(use/time.Second)) //nolint:gosec // 同上
		if err != nil {
			return err
		}
		if !okAct {
			return errs.Newf(errs.Conflict, "这条提议已经处理过或已过期")
		}
		row.Status, row.ActivatedAt, row.ConfirmedBy, row.ConfirmedAt = RuleStatusActive, &now, by, &now
		row.TTLSeconds, row.ExpiresAt = int32(use/time.Second), now.Add(use) //nolint:gosec // TTL 最长 30 天，秒数远小于 int32
		out, _ = ruleFromRow(row)
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefenseRuleConfirm, ResourceType: "node_defense_rule",
			Data: map[string]any{"rule_id": id, "prefix": row.Prefix, "level": row.Level, "ttl_seconds": row.TTLSeconds, "reason": reason},
		})
	})
	if err != nil {
		return DefenseRule{}, err
	}
	s.publishQuietly(ctx)
	return out, nil
}

// RevokeDefenseRule 撤销一条在途规则（待确认的提议也可以直接驳回）。note 是人工原因，必填并进审计。
func (s *Service) RevokeDefenseRule(ctx context.Context, id int64, note string) error {
	reason, err := requireDefenseReason("撤销", note)
	if err != nil {
		return err
	}
	by := actorID(ctx)
	now := s.clock().UTC().Truncate(time.Microsecond)
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		row, ok, err := s.repo.RevokeDefenseRule(ctx, id, by, now)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefenseRuleRevoke, ResourceType: "node_defense_rule",
			Data: map[string]any{"rule_id": id, "prefix": row.Prefix, "level": row.Level, "was": row.Status, "reason": reason},
		})
	})
	if err != nil {
		return err
	}
	s.publishQuietly(ctx)
	return nil
}

// defenseRuleHistoryLimit 是规则列表里带的已撤销、已到期规则的条数上限；在途的全部列出。
const defenseRuleHistoryLimit = 500

// ListDefenseRules 列出全部在途规则和最近 7 天撤销或到期的，待确认的在前。
func (s *Service) ListDefenseRules(ctx context.Context) ([]DefenseRule, error) {
	now := s.clock().UTC()
	rows, err := s.repo.ListDefenseRules(ctx, now.Add(-7*24*time.Hour), defenseRuleHistoryLimit)
	if err != nil {
		return nil, err
	}
	out := make([]DefenseRule, 0, len(rows))
	for _, r := range rows {
		if rule, ok := ruleFromRow(r); ok {
			if (rule.Status == RuleStatusActive || rule.Status == RuleStatusPending) && !rule.ExpiresAt.After(now) {
				rule.Status = RuleStatusExpired // 还没被清扫到，但已经到期
			}
			out = append(out, rule)
		}
	}
	return out, nil
}

// DefensePolicy 是一条策略预置的当前状态。
type DefensePolicy struct {
	Key       string
	Mode      string
	Revision  int64
	Note      string
	UpdatedAt time.Time
	UpdatedBy *uuid.UUID
}

func policyFrom(r repo.DefensePolicyRow) DefensePolicy {
	return DefensePolicy{Key: r.Key, Mode: r.Mode, Revision: r.Revision, Note: r.Note, UpdatedAt: r.UpdatedAt.UTC(), UpdatedBy: r.UpdatedBy}
}

// DefensePolicyCN 读「国内机房」策略。
func (s *Service) DefensePolicyCN(ctx context.Context) (DefensePolicy, error) {
	return s.DefensePolicy(ctx, PolicyCNDatacenter)
}

// DefensePolicy 读一条策略；库里没有时按 off 返回。
func (s *Service) DefensePolicy(ctx context.Context, key string) (DefensePolicy, error) {
	r, ok, err := s.repo.GetDefensePolicy(ctx, key)
	if err != nil {
		return DefensePolicy{}, err
	}
	if !ok {
		return DefensePolicy{Key: key, Mode: DefenseModeOff}, nil
	}
	return policyFrom(r), nil
}

// UpdateDefensePolicyCN 改「国内机房」策略的模式。改动进审计，原因选填；
// 切到 enforce 按误判回放的风险等级确认（defense_risk.go：门禁全过直接开，其余按等级要确认、原因、确认语）。
func (s *Service) UpdateDefensePolicyCN(ctx context.Context, mode, note string, ack EnforceAck) (DefensePolicy, error) {
	return s.updateDefensePolicy(ctx, PolicyCNDatacenter, mode, note, ack)
}

func (s *Service) updateDefensePolicy(ctx context.Context, key, mode, note string, ack EnforceAck) (DefensePolicy, error) {
	note = strings.TrimSpace(note)
	fields := map[string]string{}
	if !validDefenseMode(mode) {
		fields["mode"] = "取值只能是 off、monitor 或 enforce"
	}
	if utf8.RuneCountInString(note) > defenseRuleNoteMax {
		fields["note"] = "原因最多 200 字"
	}
	if len(fields) > 0 {
		return DefensePolicy{}, errs.Invalid(fields)
	}
	by := actorID(ctx)
	now := s.clock().UTC().Truncate(time.Microsecond)
	var out DefensePolicy
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		old, ok, err := s.repo.GetDefensePolicy(ctx, key)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		if old.Mode == mode {
			out = policyFrom(old)
			return nil
		}
		gateReasons := []string{}
		risk := RiskOK
		if key == PolicyCNDatacenter && mode == DefenseModeEnforce {
			rep, err := s.DomesticDatacenterReplay(ctx)
			if err != nil {
				return errs.Wrap(errs.Internal, err)
			}
			if err := checkEnforceAck(rep.Risk, ack, note); err != nil {
				return err
			}
			gateReasons, risk = rep.GateReasons, rep.Risk
		}
		row, err := s.repo.UpdateDefensePolicy(ctx, key, mode, note, by, now)
		if err != nil {
			return err
		}
		out = policyFrom(row)
		data := map[string]any{"policy": key, "from": old.Mode, "to": mode, "revision": row.Revision, "reason": note, "gate": gateReasons}
		if key == PolicyCNDatacenter && mode == DefenseModeEnforce {
			// 手动开启时的风险等级进审计：等级大于 1 说明是带着没通过的门禁开的
			data["risk_level"] = int(risk)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefensePolicy, ResourceType: "node_defense_policy",
			// 用 reason 而不是 note：审计列表把 data->>'reason' 直接显示成「原因」，note 只进展开详情
			Data: data,
		})
	})
	if err != nil {
		return DefensePolicy{}, err
	}
	s.publishQuietly(ctx)
	return out, nil
}
