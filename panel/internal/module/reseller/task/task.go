// Package task 是 reseller 模块的 asynq 任务：每天清理到期满 30 天没续的分销订阅（关闭订阅、注销挂靠账号）。
package task

import (
	"context"
	"fmt"
	"time"

	"github.com/hibiken/asynq"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/reseller/service"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// TypeSweepExpired 是分销到期清理任务。
const TypeSweepExpired = "reseller:sweep_expired"

// Service 是任务用到的 service 方法；*service.Service 实现。
type Service interface {
	RefreshShops(context.Context) error
	SweepExpiredAccounts(ctx context.Context, dryRun bool) (service.SweepReport, error)
}

var _ Service = (*service.Service)(nil)

// Module 注册 reseller 的 asynq 任务与定时调度。
type Module struct{ svc Service }

// New 构造任务模块。
func New(svc Service) *Module { return &Module{svc: svc} }

// Register 把任务处理函数挂到 mux。
func (m *Module) Register(mux *asynq.ServeMux) {
	mux.HandleFunc("reseller:shops", func(ctx context.Context, _ *asynq.Task) error { return m.svc.RefreshShops(ctx) })
	mux.HandleFunc(TypeSweepExpired, m.sweep)
}

// Periodic 声明每天一次的到期清理（一次最多一批，处理不完明天接着来）。
func (m *Module) Periodic() []jobs.Periodic {
	return []jobs.Periodic{{
		Cronspec: "*/2 * * * *", Type: "reseller:shops",
		Opts: []asynq.Option{asynq.Queue("low"), asynq.MaxRetry(0), asynq.Timeout(110 * time.Second), asynq.Unique(115 * time.Second)},
	}, {
		Cronspec: "17 4 * * *",
		Type:     TypeSweepExpired,
		Opts: []asynq.Option{
			asynq.Queue("low"),
			asynq.MaxRetry(0),
			asynq.Timeout(10 * time.Minute),
			asynq.Unique(23 * time.Hour),
		},
	}}
}

func (m *Module) sweep(ctx context.Context, _ *asynq.Task) error {
	rep, err := m.svc.SweepExpiredAccounts(ctx, false)
	if err != nil {
		return fmt.Errorf("分销到期清理（已处理 %d 份，注销 %d 份，出错 %d 份）: %w", rep.Due, rep.Purged, rep.Failed, err)
	}
	if rep.Due > 0 {
		plog.From(ctx).Info("分销到期清理", zap.Int("due", rep.Due), zap.Int("purged", rep.Purged), zap.Int("failed", rep.Failed))
	}
	return nil
}
