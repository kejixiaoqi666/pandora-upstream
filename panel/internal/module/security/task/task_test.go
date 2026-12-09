package task

// security 任务模块（节点防御的五个定时任务，2026-11-12 批 4.5b 从 node 迁入）的单测：排期、选项、注册与错误包装。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hibiken/asynq"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/jobs"
)

type fakeSvc struct {
	publishes  int
	publishRet service.PublishResult
	publishErr error

	decides   int
	decideRet service.DecideResult
	decideErr error

	crowdsecSyncs int
	crowdsecErr   error

	alertRuns int
	alertRet  service.DefenseAlertResult
	alertErr  error

	dailyRuns int
	dailyErr  error

	purges   int
	purgeErr error

	coUseRuns int
	coUseRet  service.CoUseEnforceResult
	coUseErr  error
}

func (f *fakeSvc) EnforceCoUseDisconnects(_ context.Context) (service.CoUseEnforceResult, error) {
	f.coUseRuns++
	return f.coUseRet, f.coUseErr
}

func (f *fakeSvc) PurgeRetention(_ context.Context) error {
	f.purges++
	return f.purgeErr
}

func (f *fakeSvc) RollupDefenseDaily(_ context.Context) (int64, error) {
	f.dailyRuns++
	return 3, f.dailyErr
}

func (f *fakeSvc) EvaluateDefenseAlerts(_ context.Context) (service.DefenseAlertResult, error) {
	f.alertRuns++
	return f.alertRet, f.alertErr
}

func (f *fakeSvc) PublishDefenseRules(_ context.Context) (service.PublishResult, error) {
	f.publishes++
	return f.publishRet, f.publishErr
}

func (f *fakeSvc) DecideDefense(_ context.Context) (service.DecideResult, error) {
	f.decides++
	return f.decideRet, f.decideErr
}

func optsOf(p []asynq.Option) (queue string, retry int, unique, timeout time.Duration) {
	retry = -1
	for _, o := range p {
		switch o.Type() {
		case asynq.QueueOpt:
			queue = o.Value().(string)
		case asynq.MaxRetryOpt:
			retry = o.Value().(int)
		case asynq.UniqueOpt:
			unique = o.Value().(time.Duration)
		case asynq.TimeoutOpt:
			timeout = o.Value().(time.Duration)
		}
	}
	return
}

// 五个任务都在，类型名与迁入前相同（已在队列与调度里，不能改）。
func TestPeriodicTypes(t *testing.T) {
	ps := New(&fakeSvc{}).Periodic()
	want := []string{"node:defense_publish", "node:defense_decide", "node:crowdsec_sync", "node:defense_alerts", "node:defense_daily", "retention:security", "guard:couse_enforce"}
	if len(ps) != len(want) {
		t.Fatalf("periodic: got %d want %d", len(ps), len(want))
	}
	for i, w := range want {
		if ps[i].Type != w {
			t.Fatalf("[%d] = %s want %s", i, ps[i].Type, w)
		}
	}
}

func TestDefensePeriodicsAndHandlers(t *testing.T) {
	ps := New(&fakeSvc{}).Periodic()
	find := func(typ string) jobs.Periodic {
		for _, p := range ps {
			if p.Type == typ {
				return p
			}
		}
		t.Fatalf("没有 %s 的定时声明", typ)
		return jobs.Periodic{}
	}
	pub, dec := find(TypeDefensePublish), find(TypeDefenseDecide)
	if pub.Cronspec != "@every 1m" || dec.Cronspec != "@every 5m" {
		t.Fatalf("频率：%q %q", pub.Cronspec, dec.Cronspec)
	}
	for _, p := range []jobs.Periodic{pub, dec} {
		queue, retry, unique, timeout := optsOf(p.Opts)
		if queue != "low" || retry != 0 || unique <= 0 || unique >= timeoutCeiling(p.Cronspec) || timeout != 2*time.Minute {
			t.Fatalf("%s opts: queue=%q retry=%d unique=%v timeout=%v", p.Type, queue, retry, unique, timeout)
		}
	}

	fp := &fakeSvc{publishRet: service.PublishResult{Seq: 3, Rules: 2, Changed: true}, decideRet: service.DecideResult{Blocked: 1}}
	mod := New(fp)
	if err := mod.defensePublish(context.Background(), asynq.NewTask(TypeDefensePublish, nil)); err != nil || fp.publishes != 1 {
		t.Fatalf("publish: err=%v calls=%d", err, fp.publishes)
	}
	if err := mod.defenseDecide(context.Background(), asynq.NewTask(TypeDefenseDecide, nil)); err != nil || fp.decides != 1 {
		t.Fatalf("decide: err=%v calls=%d", err, fp.decides)
	}
	sentinel := errors.New("boom")
	fp = &fakeSvc{publishErr: sentinel, decideErr: sentinel}
	if err := New(fp).defensePublish(context.Background(), asynq.NewTask(TypeDefensePublish, nil)); !errors.Is(err, sentinel) {
		t.Fatalf("publish 错误应原样包装返回：%v", err)
	}
	if err := New(fp).defenseDecide(context.Background(), asynq.NewTask(TypeDefenseDecide, nil)); !errors.Is(err, sentinel) {
		t.Fatalf("decide 错误应原样包装返回：%v", err)
	}
}

// 风控保留期清理走 asynq（才有 jobs 的积压告警）：每小时、低优先级、不重试，错误原样包装返回。
func TestRetentionPeriodicAndHandler(t *testing.T) {
	var p jobs.Periodic
	for _, x := range New(&fakeSvc{}).Periodic() {
		if x.Type == TypeRetention {
			p = x
		}
	}
	queue, retry, unique, timeout := optsOf(p.Opts)
	if p.Cronspec != "@every 1h" || queue != "low" || retry != 0 || unique <= timeout || unique >= time.Hour {
		t.Fatalf("retention: cron=%q queue=%q retry=%d unique=%v timeout=%v", p.Cronspec, queue, retry, unique, timeout)
	}
	sentinel := errors.New("boom")
	fp := &fakeSvc{purgeErr: sentinel}
	if err := New(fp).retention(context.Background(), asynq.NewTask(TypeRetention, nil)); !errors.Is(err, sentinel) || fp.purges != 1 {
		t.Fatalf("retention 错误应原样包装返回：%v calls=%d", err, fp.purges)
	}
}

// timeoutCeiling 是定时任务去重窗口的上限：不能超过一个周期。
func timeoutCeiling(cron string) time.Duration {
	if cron == "@every 5m" {
		return 5 * time.Minute
	}
	return time.Minute
}

func (f *fakeSvc) SyncCrowdSec(_ context.Context) (bool, error) {
	f.crowdsecSyncs++
	return false, f.crowdsecErr
}

func TestDefenseAlertsScheduleAndWrapsError(t *testing.T) {
	var e *jobs.Periodic
	ps := New(&fakeSvc{}).Periodic()
	for i := range ps {
		if ps[i].Type == TypeDefenseAlerts {
			e = &ps[i]
		}
	}
	if e == nil || e.Cronspec != "@every 1m" {
		t.Fatalf("defense alerts periodic = %+v", e)
	}
	queue, retry, unique, timeout := optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 50*time.Second || timeout != time.Minute {
		t.Fatalf("defense alerts opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}
	fp := &fakeSvc{alertRet: service.DefenseAlertResult{Raised: 2, Sent: 1}}
	if err := New(fp).defenseAlerts(context.Background(), asynq.NewTask(TypeDefenseAlerts, nil)); err != nil || fp.alertRuns != 1 {
		t.Fatalf("alerts: err=%v runs=%d", err, fp.alertRuns)
	}
	sentinel := errors.New("notify down")
	err := New(&fakeSvc{alertErr: sentinel}).defenseAlerts(context.Background(), asynq.NewTask(TypeDefenseAlerts, nil))
	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
	mux := asynq.NewServeMux()
	New(&fakeSvc{}).Register(mux)
	if _, pattern := mux.Handler(asynq.NewTask(TypeDefenseAlerts, nil)); pattern != TypeDefenseAlerts {
		t.Fatalf("没注册到 mux：%q", pattern)
	}
}

func TestDefenseDailyScheduleAndWrapsError(t *testing.T) {
	var e *jobs.Periodic
	ps := New(&fakeSvc{}).Periodic()
	for i := range ps {
		if ps[i].Type == TypeDefenseDaily {
			e = &ps[i]
		}
	}
	if e == nil || e.Cronspec != "@every 1h" {
		t.Fatalf("defense daily periodic = %+v", e)
	}
	queue, retry, unique, timeout := optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 50*time.Minute || timeout != 2*time.Minute {
		t.Fatalf("defense daily opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}
	fp := &fakeSvc{}
	if err := New(fp).defenseDaily(context.Background(), asynq.NewTask(TypeDefenseDaily, nil)); err != nil || fp.dailyRuns != 1 {
		t.Fatalf("daily: err=%v runs=%d", err, fp.dailyRuns)
	}
	sentinel := errors.New("db down")
	if err := New(&fakeSvc{dailyErr: sentinel}).defenseDaily(context.Background(), asynq.NewTask(TypeDefenseDaily, nil)); !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
	mux := asynq.NewServeMux()
	New(&fakeSvc{}).Register(mux)
	if _, pattern := mux.Handler(asynq.NewTask(TypeDefenseDaily, nil)); pattern != TypeDefenseDaily {
		t.Fatalf("没注册到 mux：%q", pattern)
	}
}

func TestCrowdSecSyncScheduleAndWrapsError(t *testing.T) {
	var e *jobs.Periodic
	ps := New(&fakeSvc{}).Periodic()
	for i := range ps {
		if ps[i].Type == TypeCrowdSecSync {
			e = &ps[i]
		}
	}
	if e == nil || e.Cronspec != "@every 1m" {
		t.Fatalf("crowdsec sync periodic = %+v", e)
	}
	queue, retry, unique, timeout := optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 50*time.Second || timeout != time.Minute {
		t.Fatalf("crowdsec sync opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}
	fp := &fakeSvc{}
	if err := New(fp).crowdsecSync(context.Background(), asynq.NewTask(TypeCrowdSecSync, nil)); err != nil || fp.crowdsecSyncs != 1 {
		t.Fatalf("sync: err=%v calls=%d", err, fp.crowdsecSyncs)
	}
	sentinel := errors.New("lapi down")
	err := New(&fakeSvc{crowdsecErr: sentinel}).crowdsecSync(context.Background(), asynq.NewTask(TypeCrowdSecSync, nil))
	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
}

func TestCoUseEnforceScheduleAndWrapsError(t *testing.T) {
	var e *jobs.Periodic
	ps := New(&fakeSvc{}).Periodic()
	for i := range ps {
		if ps[i].Type == TypeCoUseEnforce {
			e = &ps[i]
		}
	}
	if e == nil || e.Cronspec != "@every 1m" {
		t.Fatalf("couse enforce periodic = %+v", e)
	}
	queue, retry, unique, timeout := optsOf(e.Opts)
	if queue != "low" || retry != 0 || unique != 50*time.Second || timeout != time.Minute {
		t.Fatalf("couse enforce opts: queue=%q retry=%d unique=%v timeout=%v", queue, retry, unique, timeout)
	}
	fp := &fakeSvc{coUseRet: service.CoUseEnforceResult{Disconnected: 1, Restored: 2}}
	if err := New(fp).coUseEnforce(context.Background(), asynq.NewTask(TypeCoUseEnforce, nil)); err != nil || fp.coUseRuns != 1 {
		t.Fatalf("couse enforce: err=%v runs=%d", err, fp.coUseRuns)
	}
	sentinel := errors.New("couse down")
	if err := New(&fakeSvc{coUseErr: sentinel}).coUseEnforce(context.Background(), asynq.NewTask(TypeCoUseEnforce, nil)); !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is: %v", err)
	}
	mux := asynq.NewServeMux()
	New(&fakeSvc{}).Register(mux)
	if _, pattern := mux.Handler(asynq.NewTask(TypeCoUseEnforce, nil)); pattern != TypeCoUseEnforce {
		t.Fatalf("没注册到 mux：%q", pattern)
	}
}
