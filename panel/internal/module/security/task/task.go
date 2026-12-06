// Package task 是 security 模块的 asynq 任务：节点防御的规则包编译签发、决策引擎、CrowdSec 同步、告警评估与按天汇总，
// 以及站点风控的保留期清理。
// 2026-11-12（批 4.5b）随节点防御从 node 迁入，任务类型名（node:defense_* 等，已在队列与调度里）与排期不变。
package task

import (
	"context"
	"fmt"
	"time"

	"github.com/hibiken/asynq"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// TypeDefensePublish 是防御规则包的编译与签发任务类型：到期规则清扫、内容有变或满 6 小时就重新签发，没变几乎没开销。
const TypeDefensePublish = "node:defense_publish"

// TypeDefenseDecide 是防御决策引擎任务类型：对近期活跃的可疑来源做画像并自动建 L4 规则、提议 L5。
const TypeDefenseDecide = "node:defense_decide"

// TypeCrowdSecSync 是 CrowdSec 决定流同步任务类型（灰名单，DEF-602）：没配置 CrowdSec 时什么都不做。
const TypeCrowdSecSync = "node:crowdsec_sync"

// TypeDefenseAlerts 是节点防御告警评估任务类型（DEF-702）：规则包被拒收、断路器触发、防御层熄火、事件激增时通知管理员群组。
const TypeDefenseAlerts = "node:defense_alerts"

// TypeDefenseDaily 是防御按天汇总任务类型：从小时汇总重算昨天与今天的按天汇总（永久保留的长期数据）。
const TypeDefenseDaily = "node:defense_daily"

// TypeRetention 是站点风控的保留期清理任务类型（B1 起从 serve 的后台循环挪来：走 asynq 才有 jobs 的积压告警）。
const TypeRetention = "retention:security"

// TypeDefenseExemptResolve 是按域名豁免的解析任务类型：解析登记的域名，把地址落库给规则编译与决策用。
const TypeDefenseExemptResolve = "node:defense_exempt_resolve"

// Service 是任务要的 security service 方法。
type Service interface {
	// PublishDefenseRules：编译并（需要时）签发规则包。签名密钥不可用、读豁免失败都返回错误，旧包不动。
	PublishDefenseRules(ctx context.Context) (service.PublishResult, error)
	// DecideDefense：跑一轮决策引擎。
	DecideDefense(ctx context.Context) (service.DecideResult, error)
	// SyncCrowdSec：拉一次 CrowdSec 决定流；返回集合是否有变化。失败时已有集合保持不动。
	SyncCrowdSec(ctx context.Context) (bool, error)
	// EvaluateDefenseAlerts：评估节点防御告警并经 notify 排给管理员群组；同一次事件只发一次。
	EvaluateDefenseAlerts(ctx context.Context) (service.DefenseAlertResult, error)
	// RollupDefenseDaily：从小时汇总重算昨天与今天的防御按天汇总，返回写了几行。
	RollupDefenseDaily(ctx context.Context) (int64, error)
	// PurgeRetention：清保留期之外的风控事件、汇总、网关历史、登录来源与到期名单。
	PurgeRetention(ctx context.Context) error
	// ResolveExemptionHosts：解析全部有效的域名豁免；单个域名失败记在行上、保留旧地址。
	ResolveExemptionHosts(ctx context.Context) (service.ExemptionHostResolveResult, error)
}

var _ Service = (*service.Service)(nil)

// Module 是 security 的任务模块。
type Module struct{ svc Service }

// New 构造 security 任务模块。
func New(svc Service) *Module { return &Module{svc: svc} }

// Register 把任务处理函数挂到 mux。
func (m *Module) Register(mux *asynq.ServeMux) {
	mux.HandleFunc(TypeDefensePublish, m.defensePublish)
	mux.HandleFunc(TypeDefenseDecide, m.defenseDecide)
	mux.HandleFunc(TypeCrowdSecSync, m.crowdsecSync)
	mux.HandleFunc(TypeDefenseAlerts, m.defenseAlerts)
	mux.HandleFunc(TypeDefenseDaily, m.defenseDaily)
	mux.HandleFunc(TypeRetention, m.retention)
	mux.HandleFunc(TypeDefenseExemptResolve, m.defenseExemptResolve)
}

// Periodic 声明规则包签发（每分钟）、决策引擎（每 5 分钟）、CrowdSec 同步与告警评估（每分钟）、按天汇总与保留期清理（每小时）、
// 域名豁免解析（每 5 分钟）。
func (m *Module) Periodic() []jobs.Periodic {
	return []jobs.Periodic{
		{
			Cronspec: "@every 1m",
			Type:     TypeDefensePublish,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(2 * time.Minute),
				asynq.Unique(50 * time.Second),
			},
		},
		{
			Cronspec: "@every 5m",
			Type:     TypeDefenseDecide,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(2 * time.Minute),
				asynq.Unique(4 * time.Minute),
			},
		},
		{
			Cronspec: "@every 1m",
			Type:     TypeCrowdSecSync,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(1 * time.Minute),
				asynq.Unique(50 * time.Second),
			},
		},
		{
			Cronspec: "@every 1m",
			Type:     TypeDefenseAlerts,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(1 * time.Minute),
				asynq.Unique(50 * time.Second),
			},
		},
		{
			Cronspec: "@every 1h",
			Type:     TypeDefenseDaily,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(2 * time.Minute),
				asynq.Unique(50 * time.Minute),
			},
		},
		{
			// 每小时一轮：每轮至多删 purgeMaxBatches 批，删不完的留给下一轮；一天里有一轮删到上限就记当天一笔
			Cronspec: "@every 1h",
			Type:     TypeRetention,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(10 * time.Minute),
				asynq.Unique(50 * time.Minute),
			},
		},
		{
			Cronspec: "@every 5m",
			Type:     TypeDefenseExemptResolve,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(2 * time.Minute),
				asynq.Unique(4 * time.Minute),
			},
		},
	}
}

// defenseExemptResolve 解析域名豁免；有变化或失败时记一条日志（失败的原因在后台豁免页上）。
func (m *Module) defenseExemptResolve(ctx context.Context, _ *asynq.Task) error {
	res, err := m.svc.ResolveExemptionHosts(ctx)
	if err != nil {
		return fmt.Errorf("域名豁免解析: %w", err)
	}
	if res.Changed > 0 || res.Failed > 0 {
		plog.From(ctx).Info("defense exempt hosts resolved", zap.Int("hosts", res.Hosts), zap.Int("changed", res.Changed), zap.Int("failed", res.Failed))
	}
	return nil
}

// defensePublish 编译并签发规则包；签发了新包才记一条信息日志，出错包装返回（MaxRetry 0，下一分钟再来）。
func (m *Module) defensePublish(ctx context.Context, _ *asynq.Task) error {
	res, err := m.svc.PublishDefenseRules(ctx)
	if err != nil {
		return fmt.Errorf("防御规则包签发: %w", err)
	}
	if res.Changed {
		plog.From(ctx).Info("defense rules published", zap.Int64("seq", res.Seq), zap.Int("rules", res.Rules))
	}
	return nil
}

// defenseDecide 跑一轮决策引擎；出错包装返回，有新建或提议时记一条信息日志。
func (m *Module) defenseDecide(ctx context.Context, _ *asynq.Task) error {
	res, err := m.svc.DecideDefense(ctx)
	if err != nil {
		return fmt.Errorf("防御决策: %w", err)
	}
	if res.Blocked > 0 || res.Proposed > 0 {
		plog.From(ctx).Info("defense decisions", zap.Int("blocked", res.Blocked), zap.Int("proposed", res.Proposed), zap.Int("exempt", res.Exempt), zap.Int("capped", res.Capped))
	}
	return nil
}

// crowdsecSync 同步 CrowdSec 决定流；出错包装返回（MaxRetry 0，下一分钟再来），错误里不含密钥。
func (m *Module) crowdsecSync(ctx context.Context, _ *asynq.Task) error {
	if _, err := m.svc.SyncCrowdSec(ctx); err != nil {
		return fmt.Errorf("CrowdSec 决定流同步: %w", err)
	}
	return nil
}

// defenseAlerts 评估一轮防御告警；有告警成立时记一条信息日志，出错包装返回（MaxRetry 0，下一分钟再来）。
func (m *Module) defenseAlerts(ctx context.Context, _ *asynq.Task) error {
	res, err := m.svc.EvaluateDefenseAlerts(ctx)
	if res.Raised > 0 {
		plog.From(ctx).Info("defense alerts", zap.Int("raised", res.Raised), zap.Int("sent", res.Sent))
	}
	if err != nil {
		return fmt.Errorf("节点防御告警评估: %w", err)
	}
	return nil
}

// defenseDaily 重算防御按天汇总；出错包装返回（MaxRetry 0，下一小时再来，任何一次都能补齐这两天）。
func (m *Module) defenseDaily(ctx context.Context, _ *asynq.Task) error {
	if _, err := m.svc.RollupDefenseDaily(ctx); err != nil {
		return fmt.Errorf("防御按天汇总: %w", err)
	}
	return nil
}

// retention 清一轮保留期之外的风控数据；出错包装返回（MaxRetry 0，下一小时再来）。
func (m *Module) retention(ctx context.Context, _ *asynq.Task) error {
	if err := m.svc.PurgeRetention(ctx); err != nil {
		return fmt.Errorf("风控保留期清理: %w", err)
	}
	return nil
}

var _ jobs.Module = (*Module)(nil)
