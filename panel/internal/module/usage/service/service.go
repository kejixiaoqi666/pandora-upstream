// Package service 是 usage 模块的业务层：节点上报的流量与在线入账（留档、经 subscription 扣量、小时汇总、在线来源与每日历史），
// 以及这些数据的读（节点列表的在线与流量、设备计数、订阅流量历史、报表聚合、防御画像的用量事实）、保留期清理与压缩。
//
// 2026-11-12 从 node 模块拆出。node 仍是入口：会话收到上报后由 node 编排（事务、重试、节点倍率、节点本周期用量），
// 在它的事务里调这里的 RecordTraffic；设备限制的策略与 strict 名单、节点名也都在 node。依赖方向 node → usage → subscription。
package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/module/usage/repo"
)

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
	retention settingssvc.RetentionSource
}

// New 构造 usage service。charger 与 keys 都必填（装配时由 subscription service 与 *crypto.Keys 提供）。
func New(r *repo.Repo, charger TrafficCharger, keys DeviceKeyHasher) *Service {
	return &Service{repo: r, charger: charger, keys: keys, now: time.Now}
}

// UseRetention 接上数据保留设置（启动装配时调用，不并发安全）。
func (s *Service) UseRetention(src settingssvc.RetentionSource) { s.retention = src }
