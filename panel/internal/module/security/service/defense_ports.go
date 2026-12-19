package service

// 节点防御（defense_*.go，2026-11-12 批 4.5b 从 node 迁入）向 node 要的节点侧事实与动作。
// 依赖方向 node → security：security 不 import node，这些由 node 的 *Service 实现、app 装配时注入。

import (
	"context"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// DefenseNodes 是节点防御用到的节点侧端口（UseDefenseNodes，在 MissingPorts 里）。
type DefenseNodes interface {
	// DefenseIntelTable 是当前 ASN 数据集与它的摘要；还没加载时表为 nil、摘要为空。
	DefenseIntelTable(ctx context.Context) (*ipintel.Table, string)
	// DefenseIntelStatus 是 ASN 数据集与拉取状态（总览展示用）。
	DefenseIntelStatus(ctx context.Context) (IPIntelStatusView, error)
	// DefenseListStatus 是各前缀名单的数据与拉取状态（总览、灰名单状态展示用）。
	DefenseListStatus(ctx context.Context) ([]IPListStatusView, error)
	// DefenseGreyLists 是配置了灰名单级别的公开名单（只是配置，不读库）。
	DefenseGreyLists(ctx context.Context) []GreyList
	// DefenseGreyListSet 是某个灰名单公开名单当前可用的前缀集合；还没有可用数据时为 nil。
	DefenseGreyListSet(ctx context.Context, name string) *ipintel.PrefixSet
	// DefenseInfraAddrs 是自家服务器与面板的地址（豁免与规则冲突检查用）。
	DefenseInfraAddrs(ctx context.Context) ([]string, error)
	// DefenseInfraExactAddrs 同 DefenseInfraAddrs，但填了 DDNS 域名、解析不出来的服务器不退回库里记的旧 IP：
	// 只列能确定现在还是自家的地址，名单按网段拉黑时豁免用。
	DefenseInfraExactAddrs(ctx context.Context) ([]string, error)
	// MarkConfigChanged 让会话层下一轮把防御开关与规则包重新推给节点。
	MarkConfigChanged(ctx context.Context)
	// DefenseServerNames 是这些服务器里在役的那些的名字（草稿、已退役、已删除与服务器表里没有的都不出现）。
	DefenseServerNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	// DefenseNodeNames 是这些节点的名字（含已删除的；节点表里没有的不出现）。
	DefenseNodeNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	// DefensePools 是这些权限组的名字与是否停用（不存在的不出现）。
	DefensePools(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]DefensePool, error)
	// DefenseServerPools 是未删除的服务器（ids 为 nil 取全部，否则只取给的）与它们未删除节点所在的权限组。
	DefenseServerPools(ctx context.Context, ids []uuid.UUID) ([]uuid.UUID, []ServerPool, error)
}

// ServerPool 是一台服务器挂在一个权限组上（经它未删除的节点）。
type ServerPool struct {
	ServerID uuid.UUID
	PoolID   uuid.UUID
}

// DefensePool 是一个权限组的名字与是否停用。
type DefensePool struct {
	Name     string
	Disabled bool
}

// GreyList 是一个灰名单公开名单。
type GreyList struct {
	Name  string // 名单全名（grey_<短名>），与 IPListStatusView.Name 同口径
	Short string
	Grey  uint8 // 命中后放在哪一级（2 降级 / 3 拖延）
}

// IPIntelStatusView 是后台展示用的 ASN 数据集状态（字段与 node 的同名视图一致，由 node 转换）。
type IPIntelStatusView struct {
	Source        string
	Loaded        bool // 进程里有可用数据
	FetchedAt     *time.Time
	Rows4, Rows6  int
	ASNs          int
	LastSuccessAt *time.Time
	LastError     string
	LastErrorAt   *time.Time
	Failures      int
	FellBack      bool
	Stale         bool
}

// IPListStatusView 是后台展示用的一个前缀名单的状态（字段与 node 的同名视图一致，由 node 转换）。
type IPListStatusView struct {
	Name          string
	Loaded        bool
	FetchedAt     *time.Time
	Rows4, Rows6  int
	LastSuccessAt *time.Time
	LastError     string
	LastErrorAt   *time.Time
	Failures      int
	FellBack      bool
	Stale         bool
}

// DefenseSealer 封存规则包签名私钥（与 node 原先用的 ECH 封存器是同一个，AAD 不变，存量密钥照常打开）。
type DefenseSealer interface {
	Seal(plain, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// UseDefenseNodes 接上节点侧端口。
func (s *Service) UseDefenseNodes(n DefenseNodes) { s.nodes = n }

// UseDefenseSealer 接上签名私钥的封存器；没装配时不签发规则包（与迁入前没装 ECH 封存器时一样）。
func (s *Service) UseDefenseSealer(sealer DefenseSealer) { s.sealer = sealer }

// classify 给来源分类（ASN、名单）；分类端口没装配时与 node 没有任何数据时一样，归为 unknown。
func (s *Service) classify(ctx context.Context, addr netip.Addr) ipintel.Class {
	if s.class == nil {
		return ipintel.Classify(ipintel.Input{})
	}
	return s.class.ClassifySource(ctx, addr)
}

// intelLoaded 报 ASN 数据集是否已加载（规则页展示用）。
func (s *Service) intelLoaded(ctx context.Context) bool {
	tbl, _ := s.nodes.DefenseIntelTable(ctx)
	return tbl != nil
}
