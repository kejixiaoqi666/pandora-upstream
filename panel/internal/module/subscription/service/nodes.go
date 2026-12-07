package service

import (
	"context"
	"strings"

	"github.com/google/uuid"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
)

// NodeQuery 是「这份订阅能拿哪些线路」的查询条件。
type NodeQuery struct {
	SubscriptionID, UserID, PlanVersionID uuid.UUID
	// PlanID 是订阅所属套餐；线路池按套餐绑定（catalog.PlanPools）
	PlanID uuid.UUID
	// UserGroupID 是订阅主人所在的用户组（权限组可以限定用户组）；没有分组为 nil
	UserGroupID *uuid.UUID
	// Admin 为真表示订阅主人是管理员：拿全部池里满足可下发条件的节点，不看套餐、池的用户组（admin_nodes.go）
	Admin bool
	// GrantOnly 为真表示订阅本身已过期、只因绑着有效的独立节点授权在拉取：只下发这些授权的节点，不下发套餐线路
	GrantOnly bool
}

// NodeSource 由 node 模块实现：返回可下发的线路，协议配置已是内核字段名，已按新鲜度分层排好序。
// 实现只读，不回调本模块的写方法。
type NodeSource interface {
	DeliverableNodes(ctx context.Context, q NodeQuery) ([]render.Node, error)
	// CoverHosts 是「入口地址（IPv4 或 IPv6）→ 伪装域名」：订阅里命中的节点 server 写伪装域名，真实地址由私有 DoH 解析（covers.go）
	CoverHosts(ctx context.Context) (map[string]string, error)
}

// UseNodeSource 只在启动装配时调用（不并发安全）。没装配时拉取与线路预览回 ErrDeliveryUnavailable（503）。
func (s *Service) UseNodeSource(n NodeSource) { s.nodes = n }

// DeliverySettings 是订阅分发要的设置读取面；*settingssvc.Service 直接满足。
type DeliverySettings interface {
	SubscriptionDelivery(ctx context.Context) (settingssvc.SubscriptionDelivery, error)
	// SiteURL 是当前生效的主域名（以 / 结尾，后台可改）：续费页、订阅链接兜底、探测的用户端源用它
	SiteURL(ctx context.Context) string
}

// Owners 是拉取时看订阅主人账号状态的读取面；*identitysvc.Service 直接满足。
type Owners interface {
	Get(ctx context.Context, id uuid.UUID) (identitysvc.User, error)
}

// Hasher 对拉取日志里的 IP、UA 做 HMAC；*crypto.Keys 直接满足。
type Hasher interface {
	HMAC(info string, data []byte) []byte
}

// FetchLimiter 是拉取与换链接用的 Redis 限流；*ratelimit.Limiter 直接满足。
type FetchLimiter interface {
	Allow(ctx context.Context, rule ratelimit.Rule, key string) error
}

// Delivery 是订阅分发（拉取、链接列表、换链接）要的依赖。只有 serve 装配；worker 只跑到期、配额滚动与保留期清理，用不到。
type Delivery struct {
	Settings DeliverySettings
	Owners   Owners
	Hasher   Hasher
	Limiter  FetchLimiter
	// Render 是渲染的可配项（配置 subscription.singbox），启动时定一次
	Render render.Options
	// DoHBase 是私有 DoH 对外的地址前缀（配置 subscription.doh_base_url，不带末尾 /）；空表示沿用订阅链接
	DoHBase string
	// DoHBackupBases 是备用私有 DoH 的地址前缀（配置 subscription.doh_backup_base_urls），DNSBackups 是备用明文 DNS
	// （配置 subscription.dns_backup_servers，udp:// 或 tcp://，只答伪装域名）；空表示没有备用
	DoHBackupBases []string
	DNSBackups     []string
	// DoHLimitPerHour 是每份凭据每小时的私有 DoH 查询上限（配置 subscription.doh_limit_per_hour）；0 用缺省 DefaultDoHLimitPerHour
	DoHLimitPerHour int
	// Extras 是订阅附加设置（信息节点、协议前缀）的读取面；nil 时全部按缺省（关）
	Extras ExtrasSettings
	// BuildTag 是当前服务构建版本标识（发版版本 + 提交），用于使订阅 ETag 在发版后自动失效
	BuildTag string
}

// UseDelivery 只在启动装配时调用（不并发安全）。没装配时拉取、链接列表、换链接回 ErrDeliveryUnavailable。
func (s *Service) UseDelivery(d Delivery) {
	dd := d
	s.delivery = &dd
}

// siteBase 是当前生效的主域名（不带末尾 /）：用户端与订阅链接兜底的公开地址。
func (d *Delivery) siteBase(ctx context.Context) string {
	return strings.TrimRight(d.Settings.SiteURL(ctx), "/")
}

// needDelivery 取已装配的分发依赖；没装配回 ErrDeliveryUnavailable。
func (s *Service) needDelivery() (*Delivery, error) {
	if s.delivery == nil || s.delivery.Settings == nil || s.delivery.Owners == nil ||
		s.delivery.Hasher == nil || s.delivery.Limiter == nil {
		return nil, ErrDeliveryUnavailable
	}
	return s.delivery, nil
}
