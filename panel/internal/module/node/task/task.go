// Package task 是 node 模块的 asynq 任务：节点数据的保留期清理、strict 设备模式的重新判定、节点流量按重置日清零、过期 ECH 密钥清理、在线升级超时巡检、IP 情报（ASN 表）刷新。
package task

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/hibiken/asynq"
	"go.uber.org/zap"
)

// TypeRetention 是节点数据保留期清理任务类型。
const TypeRetention = "retention:node"

// TypeDevicesStrict 是 strict 设备模式的重新判定任务类型。
const TypeDevicesStrict = "devices:strict"

// TypeTrafficReset 是节点流量按重置日清零的任务类型。
const TypeTrafficReset = "node:traffic_reset"

// TypeECHPurge 是过期 ECH 密钥清理任务类型。
const TypeECHPurge = "node:ech_purge"

// TypeUpgradeWatch 是在线升级超时巡检任务类型（过了期限仍未结束的任务标为 timed_out）。
const TypeUpgradeWatch = "node:upgrade_watch"

// TypeIPIntelRefresh 是 IP 情报（ASN 表）刷新任务类型：条件请求数据源，源没变就几乎没开销。
const TypeIPIntelRefresh = "node:ipintel_refresh"

// TypeIPListsRefresh 是前缀名单刷新任务类型：Tor 出口名单变化快（每天），云厂商地址段每周几次。
const TypeIPListsRefresh = "node:iplists_refresh"

// TypeGeoSiteRefresh 是 v2fly 域名表（分流的「域名分类」条件）刷新任务类型：每 10 分钟查一次，只在有启用的规则用到时才出网，
// 有数据后 6 小时比一次发布处的校验和（判断在 service 的 RefreshGeoSite）。
const TypeGeoSiteRefresh = "node:geosite_refresh"

// TypeRouteExitProbe 是链式组路由解锁出口的探测任务类型：每分钟真连一次，连续失败停注入、恢复后注回。
const TypeRouteExitProbe = "node:route_exit_probe"

// TypeCompact 是节点历史数据分级压缩任务类型：指标降采样、流量留档清原文、节点 × 订阅小时汇总按日合并（保留期不变，越旧留得越稀）。
const TypeCompact = "node:compact"

const (
	purgeBatch = 5000
	maxBatches = 200
)

// Service 是任务用到的 node service 方法。
type Service interface {
	PurgeRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error)
	// RecheckStrictDevices：strict 模式下重算超限订阅集合，变了推进名单纪元；loose 时什么都不做。
	RecheckStrictDevices(ctx context.Context) error
	// ResetDueNodeTraffic：对设了重置日的节点按周期起点清零用量。
	ResetDueNodeTraffic(ctx context.Context) (int, error)
	// PurgeRetiredECHKeys：删除过渡期已过的旧 ECH 密钥。
	PurgeRetiredECHKeys(ctx context.Context) (int64, error)
	// WatchUpgrades：把过了期限仍未结束的在线升级任务标为 timed_out，返回改了几条。
	WatchUpgrades(ctx context.Context) (int, error)
	// RefreshIPIntel：拉一次 ASN 数据源并在合格时替换生效版；返回是否换了数据。守卫拒绝、网络错误都返回错误，旧数据不动。
	RefreshIPIntel(ctx context.Context) (bool, error)
	// RefreshIPLists：逐个拉前缀名单（Tor 出口、云厂商地址段），各自合格才替换；返回换了数据的个数，有名单失败时返回合并后的错误。
	RefreshIPLists(ctx context.Context) (int, error)
	// RefreshGeoSite：有启用的规则用到域名分类时拉一次 v2fly 域名表，校验合格才替换生效版并推进配置纪元；返回是否换了数据。
	RefreshGeoSite(ctx context.Context) (bool, error)
	// RefreshGreyLists：同上，只拉配置里的灰名单名单。
	RefreshGreyLists(ctx context.Context) (int, error)
	// ProbeRouteExits：探测链式组路由用到的解锁出口，状态翻转时推进配置纪元。
	ProbeRouteExits(ctx context.Context) error
	// CompactHistory：跑一轮历史数据分级压缩，返回各步处理的行数；可重复执行。
	CompactHistory(ctx context.Context) (service.CompactResult, error)
}

// Module 注册 node 相关的 asynq 任务与定时调度。
type Module struct {
	svc Service
	now func() time.Time
}

// New 构造 node 任务模块；时钟默认为 time.Now。
func New(svc Service) *Module {
	return &Module{svc: svc, now: time.Now}
}

// Register 把任务处理函数挂到 mux。
func (m *Module) Register(mux *asynq.ServeMux) {
	mux.HandleFunc(TypeRetention, m.retention)
	mux.HandleFunc(TypeDevicesStrict, m.devicesStrict)
	mux.HandleFunc(TypeTrafficReset, m.trafficReset)
	mux.HandleFunc(TypeECHPurge, m.echPurge)
	mux.HandleFunc(TypeUpgradeWatch, m.upgradeWatch)
	mux.HandleFunc(TypeIPIntelRefresh, m.ipIntelRefresh)
	mux.HandleFunc(TypeIPListsRefresh, m.ipListsRefresh)
	mux.HandleFunc(TypeGeoSiteRefresh, m.geoSiteRefresh)
	mux.HandleFunc(TypeRouteExitProbe, m.routeExitProbe)
	mux.HandleFunc(TypeCompact, m.compact)
}

// compact 跑一轮历史数据分级压缩；做到哪算哪（已做的不回退），出错包装返回（MaxRetry 0，明天接着做）。
func (m *Module) compact(ctx context.Context, _ *asynq.Task) error {
	res, err := m.svc.CompactHistory(ctx)
	plog.From(ctx).Info("node compact done", zap.Int64("metrics_thinned", res.MetricsThinned),
		zap.Int64("reports_trimmed", res.ReportsTrimmed), zap.Int64("hourly_merged", res.HourlyMerged))
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		return fmt.Errorf("节点历史数据压缩: %w", err)
	}
	return nil
}

// Periodic 声明节点数据保留期清理（每天凌晨）、strict 设备判定（每分钟）、节点流量重置（每 5 分钟）、过期 ECH 密钥清理（每小时）与在线升级超时巡检（每分钟）。
func (m *Module) Periodic() []jobs.Periodic {
	return []jobs.Periodic{
		{
			Cronspec: "44 3 * * *",
			Type:     TypeRetention,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(10 * time.Minute),
				asynq.Unique(23 * time.Hour),
			},
		},
		{
			Cronspec: "@every 1m",
			Type:     TypeDevicesStrict,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(30 * time.Second),
				asynq.Unique(50 * time.Second),
			},
		},
		{
			Cronspec: "@every 5m",
			Type:     TypeTrafficReset,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(1 * time.Minute),
				asynq.Unique(4 * time.Minute),
			},
		},
		{
			Cronspec: "@every 1h",
			Type:     TypeECHPurge,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(1 * time.Minute),
				asynq.Unique(50 * time.Minute),
			},
		},
		{
			Cronspec: "@every 1m",
			Type:     TypeUpgradeWatch,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(30 * time.Second),
				asynq.Unique(50 * time.Second),
			},
		},
		{
			Cronspec: "@every 1h",
			Type:     TypeIPIntelRefresh,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(5 * time.Minute),
				asynq.Unique(50 * time.Minute),
			},
		},
		{
			Cronspec: "@every 6h",
			Type:     TypeIPListsRefresh,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(5 * time.Minute),
				asynq.Unique(5 * time.Hour),
			},
		},
		{
			Cronspec: "@every 10m",
			Type:     TypeGeoSiteRefresh,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(5 * time.Minute),
				asynq.Unique(9 * time.Minute),
			},
		},
		{
			Cronspec: "@every 1m",
			Type:     TypeRouteExitProbe,
			Opts: []asynq.Option{
				asynq.MaxRetry(0),
				asynq.Timeout(40 * time.Second),
				asynq.Unique(50 * time.Second),
			},
		},
		{
			// 排在保留期清理（03:44）之后：先删过期的，再压剩下的
			Cronspec: "14 4 * * *",
			Type:     TypeCompact,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(10 * time.Minute),
				asynq.Unique(23 * time.Hour),
			},
		},
	}
}

// retention 逐表清理。一张表出错不挡后面的表：接着清，删到批数上限的照样经 PurgeInBatches 记下（积压告警靠它），
// 错误最后一起返回；只有 ctx 取消或到期才停。
func (m *Module) retention(ctx context.Context, _ *asynq.Task) error {
	now := m.now()
	perTable := make(map[string]int64, len(service.RetentionTables))
	var total int64
	var errs []error

	for _, table := range service.RetentionTables {
		tableDeleted, err := jobs.PurgeInBatches(ctx, purgeBatch, maxBatches, func(ctx context.Context, limit int) (int64, error) {
			return m.svc.PurgeRetention(ctx, table, now, limit)
		})
		perTable[table] = tableDeleted
		total += tableDeleted
		if err != nil {
			// 取消或到期就停在这里。不停也不会再动库（PurgeInBatches 每批开头先看 ctx），只是给后面每张表各添一条「已取消」，
			// 所以「取消后停」的用例删掉这段也照样绿；留着让返回的错误只说一次取消。
			if ctx.Err() != nil {
				return errors.Join(append(errs, err)...)
			}
			errs = append(errs, fmt.Errorf("节点数据保留期清理 %s: %w", table, err))
		}
	}
	fields := make([]zap.Field, 0, len(service.RetentionTables)+1)
	fields = append(fields, zap.Int64("total", total))
	for _, table := range service.RetentionTables {
		fields = append(fields, zap.Int64(table, perTable[table]))
	}
	plog.From(ctx).Info("node retention done", fields...)
	return errors.Join(errs...) // 没出错时是 nil
}

// devicesStrict 调 service 重新判定；出错原样返回（MaxRetry 0，下一分钟再算）。
func (m *Module) devicesStrict(ctx context.Context, _ *asynq.Task) error {
	if err := m.svc.RecheckStrictDevices(ctx); err != nil {
		return fmt.Errorf("strict 设备判定: %w", err)
	}
	return nil
}

// trafficReset 调 service 对到期节点流量清零；出错原样包装返回。
func (m *Module) trafficReset(ctx context.Context, _ *asynq.Task) error {
	if _, err := m.svc.ResetDueNodeTraffic(ctx); err != nil {
		return fmt.Errorf("节点流量按重置日清零: %w", err)
	}
	return nil
}

// echPurge 调 service 清理过期 ECH 密钥。
func (m *Module) echPurge(ctx context.Context, _ *asynq.Task) error {
	if _, err := m.svc.PurgeRetiredECHKeys(ctx); err != nil {
		return fmt.Errorf("清理过期 ECH 密钥: %w", err)
	}
	return nil
}

// upgradeWatch 调 service 做在线升级超时巡检；出错包装返回（MaxRetry 0，下一分钟再巡）。
func (m *Module) upgradeWatch(ctx context.Context, _ *asynq.Task) error {
	n, err := m.svc.WatchUpgrades(ctx)
	if err != nil {
		return fmt.Errorf("在线升级超时巡检: %w", err)
	}
	if n > 0 {
		plog.From(ctx).Info("node upgrade watch timed out jobs", zap.Int("timed_out", n))
	}
	return nil
}

// ipIntelRefresh 刷新 ASN 数据；失败包装返回（MaxRetry 0，下个整点再来），状态与告警日志由 service 记。
func (m *Module) ipIntelRefresh(ctx context.Context, _ *asynq.Task) error {
	if _, err := m.svc.RefreshIPIntel(ctx); err != nil {
		return fmt.Errorf("IP 情报数据刷新: %w", err)
	}
	return nil
}

// ipListsRefresh 刷新前缀名单：先基础名单、再灰名单，一边失败不耽误另一边；任一名单失败都包装返回（MaxRetry 0，下个周期再来），状态与告警日志由 service 记。
func (m *Module) ipListsRefresh(ctx context.Context, _ *asynq.Task) error {
	_, baseErr := m.svc.RefreshIPLists(ctx)
	_, greyErr := m.svc.RefreshGreyLists(ctx)
	if err := errors.Join(baseErr, greyErr); err != nil {
		return fmt.Errorf("前缀名单刷新: %w", err)
	}
	return nil
}

// geoSiteRefresh 刷新 v2fly 域名表；失败包装返回（MaxRetry 0，下个周期再来），状态与告警日志由 service 记。
func (m *Module) geoSiteRefresh(ctx context.Context, _ *asynq.Task) error {
	if _, err := m.svc.RefreshGeoSite(ctx); err != nil {
		return fmt.Errorf("域名分类数据刷新: %w", err)
	}
	return nil
}

func (m *Module) routeExitProbe(ctx context.Context, _ *asynq.Task) error {
	if err := m.svc.ProbeRouteExits(ctx); err != nil {
		return fmt.Errorf("解锁出口探测: %w", err)
	}
	return nil
}

var _ jobs.Module = (*Module)(nil)
