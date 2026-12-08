package service

import (
	"context"
	"encoding/json"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"go.uber.org/zap"
)

// 订阅不活跃暂停这一组的键（2026-12-08 用户定）：开启后，判定窗口内节点流量低于门槛的订阅暂停拉取。
const (
	keyInactivityEnabled   = "subscription.inactivity_pause.enabled"      // bool，缺省 false
	keyInactivityDays      = "subscription.inactivity_pause.days"         // int，7–90，缺省 15
	keyInactivityThreshold = "subscription.inactivity_pause.threshold_mb" // int，1–102400，缺省 100
)

// 不活跃暂停的取值范围与缺省。
const (
	InactivityMinDays         = 7
	InactivityMaxDays         = 90
	InactivityMinThresholdMB  = 1
	InactivityMaxThresholdMB  = 102400
	defaultInactivityDays     = 15
	defaultInactivityThreshMB = 100
	auditInactivityChanged    = "subscription.inactivity_settings_changed"
)

var inactivityKeys = []string{keyInactivityEnabled, keyInactivityDays, keyInactivityThreshold}

// InactivityPause 是订阅不活跃暂停的策略：Enabled 总开关；Days 天内节点流量（上下行合计）低于 ThresholdMB 即暂停。
type InactivityPause struct {
	Enabled     bool
	Days        int
	ThresholdMB int
}

// ThresholdBytes 是门槛的字节数（MB 按 1024*1024）。
func (p InactivityPause) ThresholdBytes() int64 { return int64(p.ThresholdMB) * 1024 * 1024 }

// DefaultInactivityPause 是缺省策略：关闭、15 天、100MB。
func DefaultInactivityPause() InactivityPause {
	return InactivityPause{Days: defaultInactivityDays, ThresholdMB: defaultInactivityThreshMB}
}

// ValidateInactivityPause 校验整份策略。
func ValidateInactivityPause(p InactivityPause) error {
	fields := map[string]string{}
	if p.Days < InactivityMinDays || p.Days > InactivityMaxDays {
		fields["days"] = "天数需在 7 到 90 之间"
	}
	if p.ThresholdMB < InactivityMinThresholdMB || p.ThresholdMB > InactivityMaxThresholdMB {
		fields["threshold_mb"] = "流量门槛需在 1 到 102400 MB 之间"
	}
	if len(fields) > 0 {
		return errs.Invalid(fields)
	}
	return nil
}

// decodeInactivity 从键值解出策略；单项非法记 warn 按缺省值（开关非法按关闭，宁可不暂停）。
func decodeInactivity(ctx context.Context, vals map[string]json.RawMessage) InactivityPause {
	p := DefaultInactivityPause()
	if raw, ok := vals[keyInactivityEnabled]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &p.Enabled); err != nil {
			plog.From(ctx).Warn("不活跃暂停开关的值非法，按关闭", zap.String("key", keyInactivityEnabled))
			p.Enabled = false
		}
	}
	readInt := func(key string, def, lo, hi int) int {
		raw, ok := vals[key]
		if !ok || len(raw) == 0 {
			return def
		}
		var v int
		if err := json.Unmarshal(raw, &v); err != nil || v < lo || v > hi {
			plog.From(ctx).Warn("不活跃暂停设置的值非法，按缺省值", zap.String("key", key))
			return def
		}
		return v
	}
	p.Days = readInt(keyInactivityDays, defaultInactivityDays, InactivityMinDays, InactivityMaxDays)
	p.ThresholdMB = readInt(keyInactivityThreshold, defaultInactivityThreshMB, InactivityMinThresholdMB, InactivityMaxThresholdMB)
	return p
}

// InactivityPause 读取订阅不活跃暂停策略。
func (s *Service) InactivityPause(ctx context.Context) (InactivityPause, error) {
	vals, err := s.store.Values(ctx, inactivityKeys)
	if err != nil {
		return InactivityPause{}, err
	}
	return decodeInactivity(ctx, vals), nil
}

// SetInactivityPause 整份写入策略；有改动才写审计。返回是否真的改了值。
func (s *Service) SetInactivityPause(ctx context.Context, p InactivityPause) (bool, error) {
	if err := ValidateInactivityPause(p); err != nil {
		return false, err
	}
	var changed bool
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		vals, err := s.store.LockValues(ctx, inactivityKeys)
		if err != nil {
			return err
		}
		changes, b, a := diff(inactivityMap(decodeInactivity(ctx, vals)), inactivityMap(p))
		if len(changes) == 0 {
			return nil
		}
		if err := s.writeChanges(ctx, changes); err != nil {
			return err
		}
		if err := s.writeAudit(ctx, auditInactivityChanged, auditResourceSettings, map[string]any{
			"group": "subscription.inactivity_pause", "before": b, "after": a,
		}); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

// inactivityMap 把策略摊成「键 → 存储值」。
func inactivityMap(p InactivityPause) map[string]any {
	return map[string]any{
		keyInactivityEnabled:   p.Enabled,
		keyInactivityDays:      p.Days,
		keyInactivityThreshold: p.ThresholdMB,
	}
}
