package service

// 防御开关的下发（特性 defense_v1）：建流对齐之后发一次当前开关；之后开关一改，配置纪元推进、
// 会话管理器的配置轮次里再对每条协商了 defense_v1 的在途会话发一次。每条会话只发修订号比已发的新的，
// 读库失败只记日志，下一轮（纪元兜底最多几秒）再试，不影响配置与名单的下发。

import (
	"context"

	"github.com/google/uuid"
	"go.uber.org/zap"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// FeatureDefenseV1 是「能收防御层上报」的能力名（Hello.features / Welcome.features）。
const FeatureDefenseV1 = "defense_v1"

// DefenseBackend 是 SessionBackend 的可选扩展：实现了才收防御上报，没实现（旧测试替身）就忽略。
type DefenseBackend interface {
	IngestDefense(ctx context.Context, serverID uuid.UUID, r securitysvc.DefenseReport) error
}

var _ DefenseBackend = (*Service)(nil)

// DefenseSettingsBackend 是 SessionBackend 的可选扩展：实现了才会把开关下发给节点。
type DefenseSettingsBackend interface {
	DefenseSettings(ctx context.Context) (securitysvc.DefenseSettings, error)
}

var _ DefenseSettingsBackend = (*Service)(nil)

// DefenseSettingsForBackend 是 SessionBackend 的可选扩展（比 DefenseSettingsBackend 精确）：实现了才能按服务器取有效开关。
// 一个面板管多台服务器，各池覆盖不同，所以下发的必须是「这台服务器」的有效开关，而不是全局那一份。
type DefenseSettingsForBackend interface {
	DefenseSettingsFor(ctx context.Context, serverID uuid.UUID) (securitysvc.DefenseSettings, error)
}

var _ DefenseSettingsForBackend = (*Service)(nil)

// loadDefenseSettings 读一台服务器的有效开关；后端只实现旧的 DefenseSettingsBackend 时退回全局开关
// （全局开关对没有覆盖的服务器就是有效开关）。读库失败时 ok 为 false，下一轮再试。
func (m *Sessions) loadDefenseSettings(ctx context.Context, serverID uuid.UUID) (cur securitysvc.DefenseSettings, ok bool) {
	if be, isBackend := m.b.(DefenseSettingsForBackend); isBackend {
		cur, err := be.DefenseSettingsFor(ctx, serverID)
		if err != nil {
			plog.From(ctx).Warn("读取服务器防御开关失败，稍后重试", zap.String("server", serverID.String()), zap.Error(err))
			return securitysvc.DefenseSettings{}, false
		}
		return cur, true
	}
	be, isBackend := m.b.(DefenseSettingsBackend)
	if !isBackend {
		return securitysvc.DefenseSettings{}, false
	}
	cur, err := be.DefenseSettings(ctx)
	if err != nil {
		plog.From(ctx).Warn("读取防御开关失败，稍后重试", zap.Error(err))
		return securitysvc.DefenseSettings{}, false
	}
	return cur, true
}

// pushDefenseFromBackend 给刚建好的会话发这台服务器的有效开关。
func (s *Session) pushDefenseFromBackend(ctx context.Context) {
	if !s.defenseV1 {
		return
	}
	if cur, ok := s.m.loadDefenseSettings(ctx, s.serverID); ok {
		s.pushDefense(cur)
	}
}

// pushDefenseAll 给全部在线会话发各自服务器的有效开关（每台服务器读一次；只发协商了 defense_v1 且修订号更新的）。
func (m *Sessions) pushDefenseAll(ctx context.Context, ids []uuid.UUID) {
	seen := make(map[uuid.UUID]securitysvc.DefenseSettings, len(ids))
	for _, id := range ids {
		for _, s := range m.sessionsOf(id) {
			if !s.defenseV1 {
				continue
			}
			cur, ok := seen[s.serverID]
			if !ok {
				var loaded bool
				if cur, loaded = m.loadDefenseSettings(ctx, s.serverID); !loaded {
					continue
				}
				seen[s.serverID] = cur
			}
			s.pushDefense(cur)
		}
	}
}

// pushDefense 在修订号比已发的新时排一条开关消息。会话在结束中、队列满时不发（下一轮再试）。
func (s *Session) pushDefense(cur securitysvc.DefenseSettings) {
	if !s.defenseV1 {
		return
	}
	s.mu.Lock()
	if cur.Revision <= s.defenseSent {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if !s.enqueue(Outbound{Kind: OutDefenseSettings, Defense: cur}) {
		return
	}
	s.mu.Lock()
	s.defenseSent = max(s.defenseSent, cur.Revision)
	s.mu.Unlock()
}

// DefenseRulesBackend 是 SessionBackend 的可选扩展：实现了才会把签名的规则包下发给节点。
type DefenseRulesBackend interface {
	CurrentDefenseBundle(ctx context.Context) (securitysvc.DefenseBundleInfo, bool, error)
}

var _ DefenseRulesBackend = (*Service)(nil)

// loadDefenseRules 读最近签发的规则包；后端没实现、还没有规则包或读库失败时 ok 为 false。
func (m *Sessions) loadDefenseRules(ctx context.Context) (info securitysvc.DefenseBundleInfo, ok bool) {
	be, isBackend := m.b.(DefenseRulesBackend)
	if !isBackend {
		return securitysvc.DefenseBundleInfo{}, false
	}
	info, found, err := be.CurrentDefenseBundle(ctx)
	if err != nil {
		plog.From(ctx).Warn("读取防御规则包失败，稍后重试", zap.Error(err))
		return securitysvc.DefenseBundleInfo{}, false
	}
	return info, found
}

// pushRulesFromBackend 给刚建好的会话发当前规则包。
func (s *Session) pushRulesFromBackend(ctx context.Context) {
	if !s.defenseV1 {
		return
	}
	if info, ok := s.m.loadDefenseRules(ctx); ok {
		s.pushRules(info)
	}
}

// pushRulesAll 给全部在线会话发当前规则包（只发协商了 defense_v1 且序号更新的）。
func (m *Sessions) pushRulesAll(ctx context.Context, ids []uuid.UUID) {
	info, ok := m.loadDefenseRules(ctx)
	if !ok {
		return
	}
	for _, id := range ids {
		for _, s := range m.sessionsOf(id) {
			s.pushRules(info)
		}
	}
}

// pushRules 在序号比已发的新时排一条规则包消息。会话在结束中、队列满时不发（下一轮再试）。
func (s *Session) pushRules(info securitysvc.DefenseBundleInfo) {
	if !s.defenseV1 {
		return
	}
	s.mu.Lock()
	if info.Seq <= s.rulesSent {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	out := DefenseRulesOut{Seq: info.Seq, Bundle: info.Bundle, Signature: info.Signature, KeyID: info.KeyID, PublicKey: info.PublicKey}
	if !s.enqueue(Outbound{Kind: OutDefenseRules, Rules: out}) {
		return
	}
	s.mu.Lock()
	s.rulesSent = max(s.rulesSent, info.Seq)
	s.mu.Unlock()
}
