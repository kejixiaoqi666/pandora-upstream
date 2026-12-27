// Package task 是 access 模块的 asynq 任务：节点访问留证的保留期清理与记录器健康评估。
package task

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hibiken/asynq"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/access/service"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// TypeHealth 是记录器健康评估任务类型：节点留证记不全、或很久没上报时给管理员群组提醒。
const TypeHealth = "access:health"

// TypePack 是旧日打包任务类型：把早于热窗口的 access_daily 逐行数据打包进 access_packed_daily（无损，见 service/pack.go）。
const TypePack = "access:pack"

// TypeSites 是网站汇总任务类型：从逐行留证重算今天与昨天各网站的访问订阅数（service/sites.go）。
const TypeSites = "access:sites"

// TypeRetention 是访问留证保留期清理任务类型。
const TypeRetention = "retention:access"

const (
	purgeBatch = 5000
	maxBatches = 200
)

// Service 是任务用到的 access service 方法。
type Service interface {
	PurgeRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error)
	// PackOld：旧日逐行数据打包（可被打断、可重跑）
	PackOld(ctx context.Context, now time.Time) (service.PackResult, error)
	// RefreshSites：重算今天与昨天的网站汇总（整份替换，可重跑）
	RefreshSites(ctx context.Context, now time.Time) error
	// EvaluateHealth：评估记录器健康并经 notify 排给管理员群组；同一次事件只发一次。
	EvaluateHealth(ctx context.Context) (service.HealthResult, error)
}

// Module 注册 access 相关的 asynq 任务与定时调度。
type Module struct {
	svc Service
	now func() time.Time
}

// New 构造 access 任务模块；时钟默认为 time.Now。
func New(svc Service) *Module {
	return &Module{svc: svc, now: time.Now}
}

// Register 把任务处理函数挂到 mux。
func (m *Module) Register(mux *asynq.ServeMux) {
	mux.HandleFunc(TypeRetention, m.retention)
	mux.HandleFunc(TypeHealth, m.health)
	mux.HandleFunc(TypePack, m.pack)
	mux.HandleFunc(TypeSites, m.sites)
}

// Periodic 声明访问留证保留期清理与旧日打包（每天凌晨）、网站汇总（每半小时）与记录器健康评估（每 10 分钟；告警自带去重键，重复评估不重发）。
func (m *Module) Periodic() []jobs.Periodic {
	return []jobs.Periodic{
		{
			Cronspec: "52 3 * * *",
			Type:     TypeRetention,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(10 * time.Minute),
				asynq.Unique(23 * time.Hour),
			},
		},
		{
			// 保留期清理之后、凌晨低峰；首轮要打完积压的十几天，给足时间，被打断下一晚接着来
			Cronspec: "12 4 * * *",
			Type:     TypePack,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(90 * time.Minute),
				asynq.Unique(23 * time.Hour),
			},
		},
		{
			Cronspec: "13,43 * * * *",
			Type:     TypeSites,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(10 * time.Minute),
				asynq.Unique(29 * time.Minute),
			},
		},
		{
			Cronspec: "@every 10m",
			Type:     TypeHealth,
			Opts: []asynq.Option{
				asynq.Queue("low"),
				asynq.MaxRetry(0),
				asynq.Timeout(1 * time.Minute),
				asynq.Unique(9 * time.Minute),
			},
		},
	}
}

// sites 重算一轮网站汇总；出错包装返回（MaxRetry 0，下一轮再来）。
func (m *Module) sites(ctx context.Context, _ *asynq.Task) error {
	if err := m.svc.RefreshSites(ctx, m.now()); err != nil {
		return fmt.Errorf("访问留证%w", err)
	}
	return nil
}

// health 评估一轮记录器健康；有告警成立时记一条信息日志，出错包装返回（MaxRetry 0，下一轮再来）。
func (m *Module) health(ctx context.Context, _ *asynq.Task) error {
	res, err := m.svc.EvaluateHealth(ctx)
	if res.Raised > 0 {
		plog.From(ctx).Info("access health alerts", zap.Int("raised", res.Raised), zap.Int("sent", res.Sent))
	}
	if err != nil {
		return fmt.Errorf("访问留证健康评估: %w", err)
	}
	return nil
}

// pack 打包一轮旧日数据；ctx 到期（被打断）算正常结束，已打完的单元不会重来。
func (m *Module) pack(ctx context.Context, _ *asynq.Task) error {
	res, err := m.svc.PackOld(ctx, m.now())
	plog.From(ctx).Info("access pack done", zap.Int("days", res.Days), zap.Int("units", res.Units), zap.Int64("rows", res.Rows))
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("访问留证旧日打包: %w", err)
	}
	return nil
}

// retention 逐表清过了保留期的行。一张表出错接着清后面的（删到批数上限的照样记积压），错误最后 errors.Join 一起返回；
// 只有 ctx 取消或到期才停。
func (m *Module) retention(ctx context.Context, _ *asynq.Task) error {
	now := m.now()
	fields := make([]zap.Field, 0, len(service.RetentionTables)+1)
	var total int64
	var errs []error
	for _, table := range service.RetentionTables {
		deleted, err := jobs.PurgeInBatches(ctx, purgeBatch, maxBatches, func(ctx context.Context, limit int) (int64, error) {
			return m.svc.PurgeRetention(ctx, table, now, limit)
		})
		total += deleted
		fields = append(fields, zap.Int64(table, deleted))
		if err != nil {
			// 取消或到期就停在这里。不停也不会再动库（PurgeInBatches 每批开头先看 ctx），只是给后面每张表各添一条「已取消」，
			// 所以「取消后停」的用例删掉这段也照样绿；留着让返回的错误只说一次取消。
			if ctx.Err() != nil {
				return errors.Join(append(errs, err)...)
			}
			errs = append(errs, fmt.Errorf("访问留证保留期清理 %s: %w", table, err))
		}
	}
	plog.From(ctx).Info("access retention done", append([]zap.Field{zap.Int64("total", total)}, fields...)...)
	return errors.Join(errs...) // 没出错时是 nil
}
