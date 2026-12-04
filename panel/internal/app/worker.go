package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	accesstask "github.com/aegispanel/aegis/internal/module/access/task"
	audittask "github.com/aegispanel/aegis/internal/module/audit/task"
	commissiontask "github.com/aegispanel/aegis/internal/module/commission/task"
	idemtask "github.com/aegispanel/aegis/internal/module/idempotency/task"
	identitytask "github.com/aegispanel/aegis/internal/module/identity/task"
	nodetask "github.com/aegispanel/aegis/internal/module/node/task"
	notifytask "github.com/aegispanel/aegis/internal/module/notify/task"
	ordertask "github.com/aegispanel/aegis/internal/module/order/task"
	paymenttask "github.com/aegispanel/aegis/internal/module/payment/task"
	reporttask "github.com/aegispanel/aegis/internal/module/report/task"
	resellertask "github.com/aegispanel/aegis/internal/module/reseller/task"
	securitytask "github.com/aegispanel/aegis/internal/module/security/task"
	subtask "github.com/aegispanel/aegis/internal/module/subscription/task"
	supporttask "github.com/aegispanel/aegis/internal/module/support/task"
	webhooktask "github.com/aegispanel/aegis/internal/module/webhook/task"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/hibiken/asynq"
	asynqmetrics "github.com/hibiken/asynq/x/metrics"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

func newWorkerCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "worker",
		Short: "启动异步任务 worker 与定时调度",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runWorker(cmd.Context(), *configPath)
		},
	}
}

func runWorker(ctx context.Context, configPath string) error {
	r, err := openRuntime(ctx, configPath)
	if err != nil {
		return err
	}
	defer r.close()

	redisOpt, err := asynqRedis(r.cfg)
	if err != nil {
		return err
	}
	svc, err := buildServices(r)
	if err != nil {
		return err
	}
	defer svc.close()
	go svc.settings.WatchSwitches(ctx)

	zapAsynq := jobs.ZapLogger{SugaredLogger: r.log.Sugar()}
	cfg := r.cfg.Worker

	srv := asynq.NewServer(redisOpt, asynq.Config{
		Concurrency:     cfg.Concurrency,
		Queues:          map[string]int{"critical": 6, "default": 3, "low": 1},
		ShutdownTimeout: cfg.ShutdownTimeout,
		Logger:          zapAsynq,
	})

	sched := asynq.NewScheduler(redisOpt, &asynq.SchedulerOpts{
		Location: time.UTC,
		Logger:   zapAsynq,
	})

	mux := asynq.NewServeMux()
	mux.Use(jobs.Middleware(r.log))
	observer := jobs.NewObserver()
	mux.Use(observer.Middleware)
	// 保留期清理连续几天删到批数上限就进告警中心（jobs/backlog.go）
	mux.Use(jobs.BacklogMiddleware(r.redis, svc.notify, nil))
	if err := jobs.Register(mux, sched, modules(svc)...); err != nil {
		return fmt.Errorf("注册任务模块: %w", err)
	}

	var pprofSrv *http.Server
	if addr := cfg.PprofAddr; addr != "" {
		pprofSrv = startPprofServer(addr)
	}

	var metricsSrv *http.Server
	if addr := cfg.MetricsAddr; addr != "" {
		reg, err := newMetricsRegistry(r)
		if err != nil {
			return err
		}
		// 队列指标（asynq_*：各队列积压、延迟、处理与失败数），每次拉取时查 Redis；Inspector 与系统状态页共用，随 svc.close 关
		reg.MustRegister(asynqmetrics.NewQueueMetricsCollector(svc.inspector))
		metricsSrv = metrics.NewServer(addr, reg)
	}

	if err := srv.Start(mux); err != nil {
		return fmt.Errorf("启动 asynq worker: %w", err)
	}
	if err := sched.Start(); err != nil {
		srv.Shutdown()
		return fmt.Errorf("启动 asynq 调度器: %w", err)
	}

	if pprofSrv != nil {
		go func() {
			if err := pprofSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				r.log.Warn("pprof 监听", zap.Error(err))
			}
		}()
	}
	if metricsSrv != nil {
		go func() {
			if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				r.log.Warn("指标监听", zap.Error(err))
			}
		}()
	}

	host, _ := os.Hostname()
	diagnosticsDone := make(chan struct{})
	go func() { defer close(diagnosticsDone); observer.Run(ctx, r.redis, host, os.Getpid(), r.log) }()
	r.log.Info("worker started", zap.Int("concurrency", cfg.Concurrency))

	<-ctx.Done()
	<-diagnosticsDone

	sched.Shutdown()
	srv.Shutdown()
	shutCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if pprofSrv != nil {
		if err := pprofSrv.Shutdown(shutCtx); err != nil {
			r.log.Warn("关闭 pprof", zap.Error(err))
		}
	}
	if metricsSrv != nil {
		if err := metricsSrv.Shutdown(shutCtx); err != nil {
			r.log.Warn("关闭指标服务", zap.Error(err))
		}
	}
	return nil
}

// modules 返回已迁移的业务任务模块；迁移时在此登记。
func modules(svc *services) []jobs.Module {
	return []jobs.Module{
		audittask.New(svc.audit, svc.settings),
		idemtask.New(svc.idem),
		identitytask.New(svc.identity),
		notifytask.New(svc.notify, svc.settings),
		paymenttask.New(svc.payment),
		ordertask.New(svc.order),
		commissiontask.New(svc.commission),
		subtask.New(svc.sub),
		nodetask.New(ipIntelGate{Service: svc.node, switches: svc.settings}), // 外部 IP 情报下载缺省关，见 ip_intel_switch.go
		securitytask.New(svc.security),
		accesstask.New(svc.access),
		supporttask.New(svc.support),
		webhooktask.New(svc.webhook, svc.settings),
		reporttask.New(svc.report),
		resellertask.New(svc.reseller),
	}
}
