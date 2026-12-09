// Package service 是 usage 模块的业务层：节点上报的流量与在线入账（留档、经 subscription 扣量、小时汇总、在线来源与每日历史），
// 以及这些数据的读（节点列表的在线与流量、设备计数、订阅流量历史、报表聚合、防御画像的用量事实）、保留期清理与压缩。
//
// 2026-11-12 从 node 模块拆出。node 仍是入口：会话收到上报后由 node 编排（事务、重试、节点倍率、节点本周期用量），
// 在它的事务里调这里的 RecordTraffic；设备限制的策略与 strict 名单、节点名也都在 node。依赖方向 node → usage → subscription。
package service

import (
	"context"
	"net/netip"
	"time"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/module/usage/repo"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// 在线来源的网络性质（重导出自 repo，供上层模块与测试对齐使用）。
const (
	SourceKindResMob     = repo.SourceKindResMob
	SourceKindDatacenter = repo.SourceKindDatacenter
	SourceKindOwn        = repo.SourceKindOwn
	SourceKindRelay      = repo.SourceKindRelay
	SourceKindUnknown    = repo.SourceKindUnknown
)

// SourceClassifier 是在线来源与扫描来源的网络性质分类端口（可选装配，不反向依赖 node / security）。
type SourceClassifier interface {
	OwnAddrs(ctx context.Context, addrs []netip.Addr) (map[netip.Addr]bool, error)
	ClassifySource(ctx context.Context, addr netip.Addr) ipintel.Class
}

// DisconnectFloorProvider 提供仍在生效期的合用短时断连租约设备下限（可选装配）。
type DisconnectFloorProvider interface {
	ActiveDisconnectFloors(ctx context.Context, now time.Time) (map[uuid.UUID]int, error)
}

// TrafficCharger 是 usage 要的订阅读写面（表归 subscription），由 subscription service 实现。
type TrafficCharger interface {
	// ChargeTraffic 在调用方事务里把一批计费流量记到订阅的配额、流量包与按日用量上，返回 uid → 订阅 id（找得到的）。
	ChargeTraffic(ctx context.Context, charges []subsvc.TrafficCharge) (map[int64]uuid.UUID, error)
	// SubscriptionIDsByNodeUIDs 批量把 node_uid 换成订阅 id（一条 SQL）。
	SubscriptionIDsByNodeUIDs(ctx context.Context, uids []int64) (map[int64]uuid.UUID, error)
}

var _ TrafficCharger = (*subsvc.Service)(nil)

// DeviceKeyHasher 是 *crypto.Keys 的 HMAC 面：在线设备键只落带密钥的摘要（InfoHMACNodeDevice）。
type DeviceKeyHasher interface {
	HMAC(info string, data []byte) []byte
}

// Service 是 usage 模块对外的业务入口。
type Service struct {
	repo    *repo.Repo
	charger TrafficCharger
	keys    DeviceKeyHasher
	now     func() time.Time
	// retention 是后台「数据保留」设置（UseRetention）；没接上（单测）按缺省值
	retention       settingssvc.RetentionSource
	classifier      SourceClassifier
	disconnectFloor DisconnectFloorProvider
}

// New 构造 usage service。charger 与 keys 都必填（装配时由 subscription service 与 *crypto.Keys 提供）。
func New(r *repo.Repo, charger TrafficCharger, keys DeviceKeyHasher) *Service {
	return &Service{repo: r, charger: charger, keys: keys, now: time.Now}
}

// UseRetention 接上数据保留设置（启动装配时调用，不并发安全）。
func (s *Service) UseRetention(src settingssvc.RetentionSource) { s.retention = src }

// UseSourceClassifier 接上来源性质分类端口（启动装配时调用，不并发安全）。
func (s *Service) UseSourceClassifier(c SourceClassifier) { s.classifier = c }

// UseDisconnectFloor 接上短时断连租约设备下限端口（启动装配时调用，不并发安全）。
func (s *Service) UseDisconnectFloor(p DisconnectFloorProvider) { s.disconnectFloor = p }
