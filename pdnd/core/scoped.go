package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// 多面板共用一个内核。
//
// 一个节点进程可以同时接入多个面板（每个面板一个身份、一条会话、一个 node.Server）。它们共用同一个
// NativeCore：端口登记表是进程级的，同机端口先到先得、冲突文案不泄露别的面板的节点（kernel/port_claims.go）。
// 内核里的入站按 tag 记账，tag 默认就是面板下发的节点 id，所以共用时必须把各面板的 tag 隔开，否则
//
//   - 两个面板碰巧（或恶意）用了同一个节点 id，后来者会把先来者的入站原地替换掉；
//   - 一个面板的流量、在线地址、用户名单会被另一个面板按同名 tag 取走。
//
// ScopedCore 就是隔开的那层：每个面板拿到自己的视图，进出内核的 tag 一律带上该面板的固定长度前缀。
// 前缀长度全进程一致，所以不同面板的 tag 空间互不相交（不会出现一个前缀是另一个前缀开头的情形）。

// TagScopeLen 是 TagScopePrefix 的长度（8 位十六进制加一个斜杠）。
const TagScopeLen = 9

// TagScopePrefix 由服务器身份（server id）派生该面板在内核里的 tag 前缀。
func TagScopePrefix(serverID string) string {
	sum := sha256.Sum256([]byte("pandora-tag\n" + serverID))
	return hex.EncodeToString(sum[:4]) + "/"
}

// ScopedCore 是共享内核上某个面板的视图，实现 Core。
//
// Start 和 Close 不动共享内核（它的生命周期归创建者）：多个面板各自的 Server 不该互相关停对方。
// 关停时的最后一轮流量由创建者调共享内核的 CloseAndDrainTraffic 一次取出，再经 Filter 按面板拆开。
type ScopedCore struct {
	inner  Core
	prefix string
}

var _ Core = (*ScopedCore)(nil)

// NewScopedCore 给共享内核 inner 建一个面板视图；prefix 通常来自 TagScopePrefix。
func NewScopedCore(inner Core, prefix string) *ScopedCore {
	return &ScopedCore{inner: inner, prefix: prefix}
}

// Prefix 是这个视图加在 tag 上的前缀。
func (s *ScopedCore) Prefix() string { return s.prefix }

func (s *ScopedCore) scoped(tag string) string { return s.prefix + tag }

// Owns 报告共享内核里的 tag 是不是这个面板的，是则返回面板自己用的名字。
func (s *ScopedCore) Owns(tag string) (string, bool) { return strings.CutPrefix(tag, s.prefix) }

// Filter 从共享内核关停时交出的「tag → 流量」表里取出属于这个面板的部分，tag 还原成面板自己的名字。
// 别的面板的条目一律不带出去：流量错报到别的面板，比丢掉更糟。
func (s *ScopedCore) Filter(all map[string][]UserTraffic) map[string][]UserTraffic {
	out := make(map[string][]UserTraffic)
	for tag, traffic := range all {
		if own, ok := s.Owns(tag); ok {
			out[own] = traffic
		}
	}
	return out
}

func (s *ScopedCore) Type() string { return s.inner.Type() }

// Start 与 Close 对共享内核不做任何事，见类型说明。
func (s *ScopedCore) Start(context.Context) error { return nil }
func (s *ScopedCore) Close() error                { return nil }

func (s *ScopedCore) retag(cfg *InboundConfig) *InboundConfig {
	if cfg == nil {
		return nil
	}
	clone := *cfg
	clone.Tag = s.scoped(cfg.Tag)
	return &clone
}

func (s *ScopedCore) ApplyInbound(cfg *InboundConfig, routing *Routing) error {
	return s.inner.ApplyInbound(s.retag(cfg), routing)
}

func (s *ScopedCore) ApplyInboundWithUsers(cfg *InboundConfig, routing *Routing, users []User) error {
	return s.inner.ApplyInboundWithUsers(s.retag(cfg), routing, users)
}

func (s *ScopedCore) SetRouting(tag string, cfg *Routing) error {
	return s.inner.SetRouting(s.scoped(tag), cfg)
}

func (s *ScopedCore) DelInbound(tag string) error { return s.inner.DelInbound(s.scoped(tag)) }

func (s *ScopedCore) AddUsers(tag string, users []User) error {
	return s.inner.AddUsers(s.scoped(tag), users)
}

func (s *ScopedCore) UpsertUsers(tag string, users []User) error {
	return s.inner.UpsertUsers(s.scoped(tag), users)
}

func (s *ScopedCore) DelUsers(tag string, uuids []string) error {
	return s.inner.DelUsers(s.scoped(tag), uuids)
}

func (s *ScopedCore) GetTraffic(tag string) ([]UserTraffic, error) {
	return s.inner.GetTraffic(s.scoped(tag))
}

func (s *ScopedCore) OnlineIPs(tag string) map[int64][]string {
	return s.inner.OnlineIPs(s.scoped(tag))
}

func (s *ScopedCore) InboundReady(tag string) error { return s.inner.InboundReady(s.scoped(tag)) }

func (s *ScopedCore) SetInboundOwner(tag, scope, nodeID string) {
	s.inner.SetInboundOwner(s.scoped(tag), scope, nodeID)
}

func (s *ScopedCore) InboundCertNotAfter(tag string) (time.Time, bool) {
	return s.inner.InboundCertNotAfter(s.scoped(tag))
}

func (s *ScopedCore) GroupHealth(tag string) []GroupMemberHealth {
	return s.inner.GroupHealth(s.scoped(tag))
}

var _ DefenseReporter = (*ScopedCore)(nil)

// DrainDefenseWindow 取这个面板的防御窗口：只带属于本面板入站的桶（tag 还原成面板自己的节点 id），
// 别的面板的入站被扫描的情况不外泄；没有入站标签的桶（监听层的失败）保留。统计是整机的，所有面板一致。
func (s *ScopedCore) DrainDefenseWindow(consumer string, now time.Time) DefenseWindow {
	dr, ok := s.inner.(DefenseReporter)
	if !ok {
		return DefenseWindow{Start: now, End: now}
	}
	w := dr.DrainDefenseWindow(s.prefix+consumer, now)
	kept := w.Buckets[:0]
	for _, b := range w.Buckets {
		if b.Inbound == "" {
			kept = append(kept, b)
			continue
		}
		if own, ok := s.Owns(b.Inbound); ok {
			b.Inbound = own
			kept = append(kept, b)
		}
	}
	w.Buckets = kept
	return w
}

var _ DefenseController = (*ScopedCore)(nil)

// ApplyPanelDefense 把本面板的开关设置应用到共享内核；取数方名带面板前缀，与 DrainDefenseWindow 一致。
// 内核没有防御层时什么都不做。
func (s *ScopedCore) ApplyPanelDefense(consumer string, settings PanelDefenseSettings) error {
	dc, ok := s.inner.(DefenseController)
	if !ok {
		return nil
	}
	return dc.ApplyPanelDefense(s.prefix+consumer, settings)
}

var _ DefenseRuleController = (*ScopedCore)(nil)

// ApplyPanelRules 把本面板的规则包应用到共享内核；规则表按面板分开存（取数方名带面板前缀）。内核没有防御层时什么都不做。
func (s *ScopedCore) ApplyPanelRules(consumer string, r PanelDefenseRules) (RulesResult, error) {
	dc, ok := s.inner.(DefenseRuleController)
	if !ok {
		return RulesResult{}, nil
	}
	return dc.ApplyPanelRules(s.prefix+consumer, r)
}
