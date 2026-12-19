// Package task 是 subscription 模块的 asynq 任务：订阅到期、配额周期滚动、拉取日志的保留期清理、独立节点授权到期。
package task

import (
	"context"
	"fmt"
	"time"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/hibiken/asynq"
	"go.uber.org/zap"
)

// 任务类型。
const (
	TypeExpire            = "subscription:expire"
	TypeRollQuota         = "subscription:roll_quota"
	TypeRetentionFetchLog = "retention:subscription_fetch_log"
	// TypeGrantExpire 是独立节点授权到期巡检：把到期的有效授权翻成 expired 并推进名单纪元（每分钟）。
	// 类型名沿用迁来之前的 node:grant_expire（2026-11-12 由 node 迁来），调度不变。
	TypeGrantExpire = "node:grant_expire"
	// TypeInactivityPause 是订阅不活跃暂停巡检（每小时；后台开关关着时空转）。
	TypeInactivityPause = "subscription:inactivity_pause"
)

const (
	expireTimeout     = time.Minute      // 一轮到期扫描的上限
	rollTimeout       = time.Minute      // 一轮配额滚动的上限
	retentionTimeout  = 5 * time.Minute  // 一次保留期清理的上限
	maxPurgeBatches   = 200              // 单次清理最多批数，删不完留给明天
	purgeBatch        = 5000             // 保留期清理每批删除的行数
	inactivityTimeout = 10 * time.Minute // 一轮不活跃巡检的上限
)

// Service 是任务用到的 service 方法。
type Service interface {
	ExpireDue(ctx context.Context) (service.ExpireStats, error)
	RollQuotas(ctx context.Context) (service.RollStats, error)
	PurgeFetchLogs(ctx context.Context, limit int) (int64, error)
	PurgeUsageDaily(ctx context.Context, limit int) (int64, error)
	// ExpireNodeGrants：把到期的独立节点授权翻成 expired，翻了就推进名单纪元；返回翻了几条。
	ExpireNodeGrants(ctx context.Context) (int64, error)
	// RollGrantTraffic：把本期已结束的独立节点流量按购买日清零（00183）；返回清了几条。
	RollGrantTraffic(ctx context.Context) (int, error)
	// RunInactivityPause：不活跃预告与暂停一轮。
	RunInactivityPause(ctx context.Context) (service.InactivityStats, error)
}

var _ Service = (*service.Service)(nil)
var _ jobs.Module = (*Module)(nil)

// Module 注册 subscription 的 asynq 任务与定时调度。
type Module struct{ svc Service }

// New 构造任务模块。
func New(svc Service) *Module { return &Module{svc: svc} }

// Register 把任务处理函数挂到 mux。
func (m *Module) Register(mux *asynq.ServeMux) {
	mux.HandleFunc(TypeExpire, m.expire)
	mux.HandleFunc(TypeRollQuota, m.rollQuota)
	mux.HandleFunc(TypeRetentionFetchLog, m.retention)
	mux.HandleFunc(TypeGrantExpire, m.grantExpire)
	mux.HandleFunc(TypeInactivityPause, m.inactivityPause)
}

// Periodic 声明订阅到期（每分钟）、配额滚动（每 10 分钟）、拉取日志保留期清理（每天凌晨）与独立节点授权到期（每分钟）。
// 周期任务不重试（下一轮就是重试），Unique 略短于周期防叠跑。
func (m *Module) Periodic() []jobs.Periodic {
	return []jobs.Periodic{
		{
			Cronspec: "@every 1m",
			Type:     TypeExpire,
			Opts: []asynq.Option{
				asynq.Queue("critical"),
				asynq.MaxRetry(0),
				asynq.Timeout(expireTimeout),
				asynq.Unique(55 * time.Second),
			},
		},
		{
			Cronspec: "@every 10m",
			Type:     TypeRollQuota,
			Opts: []asynq.Option{
				asynq.Queue("critical"),
				asynq.MaxRetry(0),
				asynq.Timeout(rollTimeout),
				asynq.Unique(9 * time.Minute),
			},
		},
		{
			// 每天一次的任务各占一分钟，占用情况见 .agents/rules/panel-app.md 的「每日任务分钟表」。
			Cronspec: "50 3 * * *",
			Type:     TypeRetentionFetchLog,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(retentionTimeout),
				asynq.Unique(23 * time.Hour),
			},
		},
		{
			Cronspec: "@every 1m",
			Type:     TypeGrantExpire,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(30 * time.Second),
				asynq.Unique(50 * time.Second),
			},
		},
		{
			Cronspec: "@every 1h",
			Type:     TypeInactivityPause,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(inactivityTimeout),
				asynq.Unique(55 * time.Minute),
			},
		},
	}
}

func (m *Module) inactivityPause(ctx context.Context, _ *asynq.Task) error {
	ctx, cancel := context.WithTimeout(ctx, inactivityTimeout)
	defer cancel()
	st, err := m.svc.RunInactivityPause(ctx)
	if err != nil {
		return fmt.Errorf("不活跃暂停巡检: %w", err)
	}
	if st.Warned > 0 || st.Paused > 0 {
		plog.From(ctx).Info("subscription inactivity pass", zap.Int("checked", st.Checked), zap.Int("warned", st.Warned), zap.Int("paused", st.Paused))
	}
	return nil
}

// grantExpire 把到期的独立节点授权翻成 expired，再把本期已结束的独立节点流量清零；出错原样包装返回（下一分钟再来）。
func (m *Module) grantExpire(ctx context.Context, _ *asynq.Task) error {
	if _, err := m.svc.ExpireNodeGrants(ctx); err != nil {
		return fmt.Errorf("独立节点授权到期巡检: %w", err)
	}
	n, err := m.svc.RollGrantTraffic(ctx)
	if err != nil {
		return fmt.Errorf("独立节点流量清零: %w", err)
	}
	if n > 0 {
		plog.From(ctx).Info("node grant traffic rolled", zap.Int("rolled", n))
	}
	return nil
}

func (m *Module) expire(ctx context.Context, _ *asynq.Task) error {
	ctx, cancel := context.WithTimeout(ctx, expireTimeout)
	defer cancel()
	stats, err := m.svc.ExpireDue(ctx)
	if stats.Expired > 0 || stats.Closed > 0 || stats.EndedProxyGraces > 0 {
		plog.From(ctx).Info("subscription expire done",
			zap.Int("expired", stats.Expired),
			zap.Int("renewal_closed", stats.Closed),
			zap.Int("revoked_credentials", stats.RevokedCredentials),
			zap.Int("ended_proxy_graces", stats.EndedProxyGraces))
	}
	if err != nil {
		return fmt.Errorf("订阅到期扫描: %w", err)
	}
	return nil
}

func (m *Module) rollQuota(ctx context.Context, _ *asynq.Task) error {
	ctx, cancel := context.WithTimeout(ctx, rollTimeout)
	defer cancel()
	stats, err := m.svc.RollQuotas(ctx)
	if err != nil {
		return fmt.Errorf("配额周期滚动: %w", err)
	}
	if stats.Rolled > 0 || stats.Cycle > 0 {
		plog.From(ctx).Info("subscription quota roll done",
			zap.Int("rolled", stats.Rolled),
			zap.Int("cycle", stats.Cycle),
			zap.Int("passes", stats.Passes))
	}
	return nil
}

func (m *Module) retention(ctx context.Context, _ *asynq.Task) error {
	ctx, cancel := context.WithTimeout(ctx, retentionTimeout)
	defer cancel()
	total, err := jobs.PurgeInBatches(ctx, purgeBatch, maxPurgeBatches, m.svc.PurgeFetchLogs)
	if err != nil {
		return fmt.Errorf("拉取日志保留期清理: %w", err)
	}
	usage, err := jobs.PurgeInBatches(ctx, purgeBatch, maxPurgeBatches, m.svc.PurgeUsageDaily)
	if err != nil {
		return fmt.Errorf("每订阅每天用量保留期清理: %w", err)
	}
	plog.From(ctx).Info("subscription fetch log retention done", zap.Int64("deleted", total), zap.Int64("usage_daily_deleted", usage))
	return nil
}
