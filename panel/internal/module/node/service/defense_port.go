package service

// 节点防御与 security 模块的两个方向（2026-11-12 批 4.5b）：防御表、规则、策略、画像、告警、灰名单与规则包签发都在 security；
// node 只留会话层的下发（session_defense.go）与 IP 情报、前缀名单的拉取。
//   - node → security：Defense 端口（UseDefense，在 MissingPorts 里），入账、开关、规则包、认证来源、保留期清理。
//   - security → node：*Service 实现 securitysvc.DefenseNodes，给服务器 / 节点 / 权限组事实、ASN 表与名单、基础设施地址与纪元推进。

import (
	"context"
	"net/netip"
	"time"

	"github.com/google/uuid"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// Defense 是 node 用到的节点防御（security 的 *Service 实现）。
type Defense interface {
	IngestDefense(ctx context.Context, serverID uuid.UUID, r securitysvc.DefenseReport) error
	DefenseSettings(ctx context.Context) (securitysvc.DefenseSettings, error)
	DefenseSettingsFor(ctx context.Context, serverID uuid.UUID) (securitysvc.DefenseSettings, error)
	CurrentDefenseBundle(ctx context.Context) (securitysvc.DefenseBundleInfo, bool, error)
	RecordAuthSources(ctx context.Context, ips []netip.Addr)
	PurgeDefenseRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error)
}

var (
	_ Defense                  = (*securitysvc.Service)(nil)
	_ securitysvc.DefenseNodes = (*Service)(nil)
)

// UseDefense 接上节点防御。
func (s *Service) UseDefense(d Defense) { s.defense = d }

// 会话层的可选扩展（DefenseBackend 等）由 *Service 转给 security。

func (s *Service) IngestDefense(ctx context.Context, serverID uuid.UUID, r securitysvc.DefenseReport) error {
	return s.defense.IngestDefense(ctx, serverID, r)
}

func (s *Service) DefenseSettings(ctx context.Context) (securitysvc.DefenseSettings, error) {
	return s.defense.DefenseSettings(ctx)
}

func (s *Service) DefenseSettingsFor(ctx context.Context, serverID uuid.UUID) (securitysvc.DefenseSettings, error) {
	return s.defense.DefenseSettingsFor(ctx, serverID)
}

func (s *Service) CurrentDefenseBundle(ctx context.Context) (securitysvc.DefenseBundleInfo, bool, error) {
	return s.defense.CurrentDefenseBundle(ctx)
}

// DefenseIntelTable 是当前 ASN 表与它的摘要（规则包内容哈希用）；还没有可用数据时表为 nil、摘要为空。
func (s *Service) DefenseIntelTable(ctx context.Context) (*ipintel.Table, string) {
	tbl := s.IPIntelTable(ctx)
	if tbl == nil {
		return nil, ""
	}
	sha := ""
	if st := s.intelState(); st != nil {
		sha = st.meta.SHA256
	}
	return tbl, sha
}

func (s *Service) DefenseIntelStatus(ctx context.Context) (securitysvc.IPIntelStatusView, error) {
	v, err := s.IPIntelStatus(ctx)
	return securitysvc.IPIntelStatusView(v), err
}

func (s *Service) DefenseListStatus(ctx context.Context) ([]securitysvc.IPListStatusView, error) {
	vs, err := s.IPListStatus(ctx)
	out := make([]securitysvc.IPListStatusView, len(vs))
	for i, v := range vs {
		out[i] = securitysvc.IPListStatusView(v)
	}
	return out, err
}

func (s *Service) DefenseGreyLists(context.Context) []securitysvc.GreyList {
	srcs, _, _ := s.lists.config()
	var out []securitysvc.GreyList
	for _, src := range srcs {
		if src.Grey != 0 {
			out = append(out, securitysvc.GreyList{Name: src.Name, Short: src.Short, Grey: src.Grey})
		}
	}
	return out
}

func (s *Service) DefenseGreyListSet(ctx context.Context, name string) *ipintel.PrefixSet {
	srcs, _, _ := s.lists.config()
	for _, src := range srcs {
		if src.Grey != 0 && src.Name == name {
			return s.ipListSet(ctx, src)
		}
	}
	return nil
}

func (s *Service) DefenseInfraAddrs(ctx context.Context) ([]string, error) {
	return s.infraAddrs(ctx, true)
}

func (s *Service) DefenseInfraExactAddrs(ctx context.Context) ([]string, error) {
	return s.infraAddrs(ctx, false)
}

func (s *Service) DefenseServerNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return s.repo.DefenseServerNames(ctx, ids)
}

func (s *Service) DefenseNodeNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return s.repo.DefenseNodeNames(ctx, ids)
}

func (s *Service) DefensePools(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]securitysvc.DefensePool, error) {
	rows, err := s.repo.PoolFacts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]securitysvc.DefensePool, len(rows))
	for _, r := range rows {
		out[r.ID] = securitysvc.DefensePool{Name: r.Name, Disabled: r.Status == "disabled"}
	}
	return out, nil
}

func (s *Service) DefenseServerPools(ctx context.Context, ids []uuid.UUID) ([]uuid.UUID, []securitysvc.ServerPool, error) {
	rows, err := s.repo.ServerPools(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	var servers []uuid.UUID
	var pairs []securitysvc.ServerPool
	seen := make(map[uuid.UUID]bool, len(rows))
	for _, r := range rows {
		if !seen[r.ServerID] {
			seen[r.ServerID] = true
			servers = append(servers, r.ServerID)
		}
		if r.PoolID != nil {
			pairs = append(pairs, securitysvc.ServerPool{ServerID: r.ServerID, PoolID: *r.PoolID})
		}
	}
	return servers, pairs, nil
}

// 灰名单公开名单的拉取守卫：灰名单通常比云名单小，下限放低；缩水 60% 以上才拒（同 Tor 出口名单）。
const (
	greyListMinRows   = 20
	greyListMaxShrink = 0.6
)

// UseGreyLists 把配置里的灰名单公开名单并进前缀名单的刷新（名单名带 grey_ 前缀，不参与 Tor / 云分类）。
// 配置先经 security 的 UseGreylist 校验（app 里先装那边），这里不再校验。
func (s *Service) UseGreyLists(lists []securitysvc.GreylistList) {
	extra := make([]ipListSource, 0, len(lists))
	for _, l := range lists {
		extra = append(extra, ipListSource{
			Name: "grey_" + l.Name, Short: l.Name, URL: l.URL, Parse: ipintel.ParsePrefixList,
			MinRows: greyListMinRows, MaxShrink: greyListMaxShrink, Grey: uint8(l.Level), //nolint:gosec // 配置校验只收级别 2 或 3
		})
	}
	s.lists.refreshMu.Lock()
	s.lists.mu.Lock()
	s.lists.extra = extra
	s.lists.mu.Unlock()
	s.lists.refreshMu.Unlock()
}
