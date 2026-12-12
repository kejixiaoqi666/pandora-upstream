// Package service 是 node 模块的业务层：服务器与节点的后台编排、权限组、
// 节点通道（接入、会话、名单与配置下发、流量入账），以及给 subscription 的可下发线路。
//
// 状态机写成转换表加 CanTransition（docs/architecture.md 第 5.4 节）；影响节点下发的写，
// 在事务里调 MarkUsersChanged / MarkConfigChanged，提交后才推进纪元（epoch.go）。
package service

import (
	"context"
	"net/netip"
	"time"

	"github.com/redis/go-redis/v9"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/geoip"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// auditWriter 是 audit service 的写入面。
type auditWriter interface {
	Write(ctx context.Context, e auditsvc.Event) error
}

// txRunner 是 *tx.Manager 的事务入口；DoAsyncCommit 只给心跳这类监控写入用。
type txRunner interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
	DoAsyncCommit(ctx context.Context, fn func(ctx context.Context) error) error
}

// Service 是 node 模块对外的唯一入口。别的模块的依赖经 Use* 在启动装配时注入（各主题文件里定义）。
type Service struct {
	repo  *repo.Repo
	tx    txRunner
	audit auditWriter
	rdb   *redis.Client
	now   func() time.Time

	// retention 是后台「数据保留」设置（retention.go 的 UseRetention）
	retention settingssvc.RetentionSource

	// DDNS 域名的解析与缓存（ddns.go）；lookupIP 为空用系统解析器，测试里换成桩
	ddns     ddnsCache
	lookupIP func(ctx context.Context, host string) ([]netip.Addr, error)
	// probeExit 探测一个解锁出口（route_exit_health.go）；为空用 probeShadowsocksExit，测试里换成桩
	probeExit func(ctx context.Context, o model.NodeOutbound) error

	// access 是访问留证的入账端口（access.go 的 UseAccess）；可选，没装配就不声明 access_v1
	access AccessSink
	// audits 是分流规则审计的端口（audit.go 的 UseAudit）；可选，没装配就不声明 audit_v1、规则不能带审计名
	audits AuditSink

	// 目录与用户组的读写面（pools_ports.go 的 UseCatalog、UseUserGroups、UseVersionsInUse）
	// grants 是名单与订阅线路读的有效独立节点授权（grant_nodes.go 的 UseNodeGrants）
	grants NodeGrants
	// sales 是删节点时下架节点商品、作废并退款授权（delete_preview.go 的 UseNodeSales，实现在 order）
	sales   NodeSales
	catalog Catalog
	groups  UserGroups
	inUse   VersionsInUse

	// 会话管理（*Sessions 经 channel.go 的 UseSessions 注入）
	sessions SessionControl

	// 节点 CA 与安装命令的对外地址（identity.go 的 UseEnrollment）
	enroll enrollState

	// idem 在签安装令牌的事务里以不可重放完成幂等认领（bootstrap.go 的 UseIdempotency）
	idem IdemCompleter

	// 流量与在线入账、用量读数（usage_port.go 的 UseUsage）
	usage Usage

	// fleet 是在线升级（fleet_port.go 的 UseFleet）
	fleet Fleet

	// 名单要的订阅、账号、套餐版本读取面（delivery.go 的 UseDelivery）
	subs     ServingSubscriptions
	users    ServingUsers
	versions PlanVersions

	// proxyRotator 按服务器换代理身份（proxy_rotation.go 的 UseProxyRotator）
	proxyRotator ProxyRotator

	// 设备限制策略、按 id 读订阅、邮箱、套餐名（devices.go 的 UseDevices）
	devSettings DeviceSettings
	devSubs     DeviceSubscriptions
	devUsers    DeviceUsers
	devPlans    DevicePlans

	geo *geoip.Resolver
	// geoSets 按国家给网段（rule_sets.go 的 UseGeoIPSets）；没有配置外部库时为 nil
	geoSets GeoIPSets
	// ruleSets 缓存编码好的规则集，geoSite 是域名表的运行态与拉取配置（rule_sets.go、geosite.go），零值可用
	ruleSets ruleSetCache
	geoSite  geoSiteRT

	// intel 是 IP 情报（ASN 表）的运行态与拉取配置（ip_intel.go），零值可用
	intel ipIntelRT
	// lists 是前缀名单（Tor 出口、云厂商地址段）的运行态与拉取配置（ip_lists.go），零值可用
	lists ipListRT
	// defense 是节点防御（security 模块，defense_port.go 的 UseDefense）：入账、开关、规则包、保留期
	defense Defense

	// rt 实时推送（realtime.go 的 UseRealtime）；nil 时不推
	rt *realtime.Publisher

	// lineCache 是订阅线路的微缓存（delivery_cache.go），构造时建好
	lineCache *deliveryCache

	// site 读站点时区（xb_ports.go 的 UseSiteSettings）：节点流量周期与时段倍率用
	site SiteSettings
	// echSealer 封存 ECH 私钥（xb_ports.go 的 UseECHSealer）
	echSealer ECHSealer

	// psk 派生 SS2022 服务端身份密钥（ss2022.go 的 UsePSKDeriver）
	psk PSKDeriver

	// transport 读节点通道的传输优先序（session_transport.go 的 UseTransportPolicy）
	transport TransportPolicy
}

// New 构造 node service。rdb 用于下发纪元（epoch.go），为 nil 时只跳过通知。
func New(r *repo.Repo, txm *tx.Manager, audit *auditsvc.Service, rdb *redis.Client) *Service {
	return &Service{repo: r, tx: txm, audit: audit, rdb: rdb, now: time.Now,
		lineCache: newDeliveryCache(deliveryCacheSize, deliveryCacheTTL)}
}

// MissingPorts 返回还没注入的必需端口名（装配完成后由 internal/app 统一检查）。
// 不算必需：sessions 与 enroll（节点通道只在 serve 里装配，见 app/node_channel.go，worker 与 admin 子命令没有）；
// geo（没放 IP 归属地数据文件时就是 nil，归属地留空）。
func (s *Service) MissingPorts() []string {
	var out []string
	for _, p := range []struct {
		name string
		ok   bool
	}{
		{"Catalog", s.catalog != nil},
		{"NodeGrants", s.grants != nil},
		{"NodeSales", s.sales != nil},
		{"UserGroups", s.groups != nil},
		{"VersionsInUse", s.inUse != nil},
		{"IdemCompleter", s.idem != nil},
		{"Usage", s.usage != nil},
		{"Fleet", s.fleet != nil},
		{"Defense", s.defense != nil},
		{"ServingSubscriptions", s.subs != nil},
		{"ServingUsers", s.users != nil},
		{"PlanVersions", s.versions != nil},
		{"ProxyRotator", s.proxyRotator != nil},
		{"DeviceSettings", s.devSettings != nil},
		{"DeviceSubscriptions", s.devSubs != nil},
		{"DeviceUsers", s.devUsers != nil},
		{"DevicePlans", s.devPlans != nil},
		{"Realtime", s.rt != nil},
		{"SiteSettings", s.site != nil},
		{"ECHSealer", s.echSealer != nil},
		{"PSKDeriver", s.psk != nil},
		{"TransportPolicy", s.transport != nil},
		{"RetentionSource", s.retention != nil},
	} {
		if !p.ok {
			out = append(out, p.name)
		}
	}
	return out
}
