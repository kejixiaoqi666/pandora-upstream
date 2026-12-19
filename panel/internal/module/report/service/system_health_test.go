package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

func (f *fakePorts) RaiseSystemAlert(_ context.Context, in notifysvc.SystemAlert) error {
	if err := f.err("RaiseSystemAlert"); err != nil {
		return err
	}
	f.sysAlerts = append(f.sysAlerts, in)
	return nil
}

type fakeQueues struct {
	st  TaskQueueStats
	err error
}

func (f fakeQueues) TaskQueueStats(context.Context) (TaskQueueStats, error) { return f.st, f.err }

func TestQueuesComponent(t *testing.T) {
	q := func(mod func(*TaskQueue)) TaskQueueStats {
		x := TaskQueue{Name: "default"}
		mod(&x)
		return TaskQueueStats{Workers: 1, Queues: []TaskQueue{{Name: "critical"}, x, {Name: "low"}}}
	}
	cases := []struct {
		name  string
		st    TaskQueueStats
		state string
		msg   string
	}{
		{"全空", q(func(*TaskQueue) {}), StateOK, ""},
		{"没有 worker", TaskQueueStats{Workers: 0, Queues: []TaskQueue{{Name: "default"}}}, StateDown, "没有在运行的 worker"},
		{"等了 30 分钟", q(func(x *TaskQueue) { x.Latency = 30 * time.Minute; x.Pending = 9 }), StateDown, "队列 default 最老一条任务已等 30 分钟"},
		{"等了 29 分钟", q(func(x *TaskQueue) { x.Latency = 29 * time.Minute }), StateWarn, "已等 29 分钟"},
		{"等了 5 分钟", q(func(x *TaskQueue) { x.Latency = 5 * time.Minute }), StateWarn, "已等 5 分钟"},
		{"等了 4 分钟", q(func(x *TaskQueue) { x.Latency = 4*time.Minute + 59*time.Second }), StateOK, ""},
		{"暂停", q(func(x *TaskQueue) { x.Paused = true }), StateWarn, "队列 default 已暂停"},
		{"在重试", q(func(x *TaskQueue) { x.Retry = 2 }), StateWarn, "2 个任务在等重试"},
		{"当天失败", q(func(x *TaskQueue) { x.FailedToday = 3 }), StateWarn, "3 次任务失败"},
		{"只有死信", q(func(x *TaskQueue) { x.Archived = 40 }), StateOK, ""},
	}
	for _, c := range cases {
		s := &Service{deps: Deps{Queues: fakeQueues{st: c.st}}}
		got := s.queuesComponent(context.Background())
		if got.State != c.state || !strings.Contains(got.Message, c.msg) {
			t.Fatalf("%s：%+v，要 %s「%s」", c.name, got, c.state, c.msg)
		}
	}

	s := &Service{deps: Deps{Queues: fakeQueues{st: q(func(x *TaskQueue) {
		x.Pending, x.Active, x.Retry, x.Archived, x.FailedToday, x.Latency = 4, 1, 2, 7, 3, 90*time.Second
	})}}}
	got := s.queuesComponent(context.Background())
	want := map[string]any{"workers": 1, "pending": 4, "active": 1, "retry": 2, "archived": 7, "failed_today": 3, "oldest_wait_seconds": 90}
	for k, v := range want {
		if got.Metrics[k] != v {
			t.Fatalf("指标 %s = %v，要 %v", k, got.Metrics[k], v)
		}
	}

	for _, s := range []*Service{{}, {deps: Deps{Queues: fakeQueues{err: errors.New("x")}}}} {
		if got := s.queuesComponent(context.Background()); got.State != StateUnknown {
			t.Fatalf("没接入或读失败应为 unknown：%+v", got)
		}
	}
}

func TestDeliveryChannelWait(t *testing.T) {
	now := testNow
	ago := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	p50, p95 := 3.4, 61.6
	cases := []struct {
		name  string
		d     notifysvc.ChannelDeliveryCounts
		state string
		wait  any
	}{
		{"没排队", notifysvc.ChannelDeliveryCounts{}, StateOK, nil},
		{"排了 29 分钟", notifysvc.ChannelDeliveryCounts{Queued: 1, OldestQueuedAt: ago(29 * time.Minute)}, StateOK, 29},
		{"排了 30 分钟", notifysvc.ChannelDeliveryCounts{Queued: 1, OldestQueuedAt: ago(30 * time.Minute)}, StateWarn, 30},
		{"排了 119 分钟", notifysvc.ChannelDeliveryCounts{Queued: 1, OldestQueuedAt: ago(119 * time.Minute)}, StateWarn, 119},
		{"排了 2 小时", notifysvc.ChannelDeliveryCounts{Queued: 1, OldestQueuedAt: ago(2 * time.Hour)}, StateDown, 120},
		{"在重试", notifysvc.ChannelDeliveryCounts{Queued: 1, Retrying: 1, OldestQueuedAt: ago(time.Minute)}, StateWarn, 1},
		{"近 24 小时有失败", notifysvc.ChannelDeliveryCounts{Failed: 9, Failed24h: 2}, StateOK, nil},
	}
	for _, c := range cases {
		got := deliveryChannelComponent("mail", "email", map[string]notifysvc.ChannelDeliveryCounts{"email": c.d}, now)
		if got.State != c.state || got.Metrics["oldest_wait_minutes"] != c.wait {
			t.Fatalf("%s：%+v，要 %s 等待 %v", c.name, got, c.state, c.wait)
		}
	}
	got := deliveryChannelComponent("mail", "email", map[string]notifysvc.ChannelDeliveryCounts{
		"email": {Sent24h: 5, Failed24h: 1, SentP50: &p50, SentP95: &p95},
	}, now)
	if got.Metrics["sent_p50_seconds"] != int64(3) || got.Metrics["sent_p95_seconds"] != int64(62) ||
		got.Metrics["sent_24h"] != int64(5) || got.Metrics["failed_24h"] != int64(1) {
		t.Fatalf("耗时与 24 小时计数：%+v", got.Metrics)
	}
	if got := deliveryChannelComponent("telegram", "telegram", nil, now); got.Metrics["sent_p95_seconds"] != nil || got.State != StateOK {
		t.Fatalf("从没投递过：%+v", got)
	}
}

func TestCertComponentResolution(t *testing.T) {
	old := probeHost
	defer func() { probeHost = old }()
	probes := map[string]hostProbe{}
	probeHost = func(_ context.Context, host string, _ time.Time) hostProbe { return probes[host] }
	run := func(domains ...string) Component {
		s := &Service{deps: Deps{Domains: fakeDomains(domains)}}
		return s.certComponent(context.Background(), testNow)
	}

	probes["a.example.test"] = hostProbe{addrs: []string{"192.0.2.1"}, days: 60}
	probes["b.example.test"] = hostProbe{addrs: []string{"192.0.2.2", "2001:db8::2"}, days: 40}
	got := run("a.example.test", "b.example.test")
	if got.State != StateOK || got.Metrics["min_days_left"] != 40 {
		t.Fatalf("都正常：%+v", got)
	}
	hosts := got.Metrics["hosts"].([]map[string]any)
	if len(hosts) != 2 || hosts[1]["host"] != "b.example.test" || len(hosts[1]["addresses"].([]string)) != 2 || hosts[1]["days_left"] != 40 {
		t.Fatalf("逐域名明细：%+v", hosts)
	}

	probes["c.example.test"] = hostProbe{addrs: []string{}, resolveErr: errors.New("no such host")}
	got = run("a.example.test", "c.example.test")
	if got.State != StateDown || !strings.Contains(got.Message, "域名解析不到：c.example.test") {
		t.Fatalf("解析不到应为 down：%+v", got)
	}
	if h := got.Metrics["hosts"].([]map[string]any)[1]; h["error"] != "解析不到" || h["days_left"] != nil {
		t.Fatalf("解析不到的那一行：%+v", h)
	}

	probes["d.example.test"] = hostProbe{addrs: []string{"192.0.2.4"}, dialErr: errors.New("refused")}
	got = run("a.example.test", "d.example.test")
	if got.State != StateWarn || !strings.Contains(got.Message, "d.example.test") {
		t.Fatalf("连不上应为 warn：%+v", got)
	}
}

type fakeDomains []string

func (f fakeDomains) PanelDomains(context.Context) []string { return f }

func TestEvaluateSystemAlerts(t *testing.T) {
	e := newTestEnv()
	e.svc.deps.Queues = fakeQueues{st: TaskQueueStats{Workers: 0}}
	e.ports.channels["email"] = notifysvc.ChannelDeliveryCounts{Retrying: 1} // warn 不报
	// 任务队列停了另记一行 warn「业务停转」（code=组件），报错分组按日志归类开修复线程
	core, logs := observer.New(zap.WarnLevel)
	e.svc.EvaluateSystemAlerts(plog.With(context.Background(), zap.New(core)))
	if st := logs.FilterMessage("业务停转").All(); len(st) != 1 || st[0].ContextMap()["code"] != "task_queues" {
		t.Fatalf("业务停转日志：%+v", logs.All())
	}
	if len(e.ports.sysAlerts) != 1 {
		t.Fatalf("只该报一条（task_queues down）：%+v", e.ports.sysAlerts)
	}
	a := e.ports.sysAlerts[0]
	if a.Component != "task_queues" || a.Name != "任务队列" || a.Day != testNow.UTC().Format("20060102") || !strings.Contains(a.Message, "worker") {
		t.Fatalf("告警内容：%+v", a)
	}

	// 写告警失败只记日志，别的照报
	e.ports.sysAlerts = nil
	e.ports.errFor["RaiseSystemAlert"] = errors.New("boom")
	e.svc.EvaluateSystemAlerts(context.Background())
	if len(e.ports.sysAlerts) != 0 {
		t.Fatal("写失败不该记下")
	}

	// 都不 down 就不报；恢复的组件（ok / warn）交给自动收口，unknown 的不算恢复
	delete(e.ports.errFor, "RaiseSystemAlert")
	e.ports.resolved = nil
	e.svc.deps.Queues = fakeQueues{st: TaskQueueStats{Workers: 2}}
	e.svc.EvaluateSystemAlerts(context.Background())
	if len(e.ports.sysAlerts) != 0 {
		t.Fatalf("没有 down 不该报：%+v", e.ports.sysAlerts)
	}
	if len(e.ports.resolved) != 1 {
		t.Fatalf("每轮收口一次：%v", e.ports.resolved)
	}
	got := e.ports.resolved[0]
	if !slices.Contains(got, "task_queues") || !slices.Contains(got, "mail") || slices.Contains(got, "disk") {
		t.Fatalf("恢复列表应含 ok / warn、不含 unknown：%v", got)
	}
}

// serve 停机时 ctx 被取消：这一轮整轮跳过，不报告警、不收口、不记连通测试结果（12-19 升级重启时
// postgres、redis 被读成 down，写告警又因 ctx 取消失败，记了三行「系统告警写入失败」）。
func TestEvaluateSystemAlertsSkipsCanceledRound(t *testing.T) {
	e := newTestEnv()
	e.svc.deps.Queues = fakeQueues{st: TaskQueueStats{Workers: 0}} // 没取消时这一项会报
	e.ports.business.pings = []paymentsvc.ProviderPing{failingPing("b")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	core, logs := observer.New(zap.WarnLevel)
	e.svc.EvaluateSystemAlerts(plog.With(ctx, zap.New(core)))
	if len(e.ports.sysAlerts) != 0 || len(e.ports.resolved) != 0 || logs.Len() != 0 {
		t.Fatalf("取消的一轮该整轮跳过：alerts=%+v resolved=%v logs=%+v", e.ports.sysAlerts, e.ports.resolved, logs.All())
	}
	if c := e.svc.paymentChannelsComponent(testNow); c.State != StateUnknown {
		t.Fatalf("取消时测出的连通结果不该记下：%+v", c)
	}
}

// 异地备份告警：没配异地不报、照常收口；配了且连续几天没传成报一条 backup_offsite（不是系统状态里单独的一行）。
func TestEvaluateSystemAlertsOffsite(t *testing.T) {
	e, dir := setupSystemStatusOK(t)
	_ = os.Remove(filepath.Join(dir, "backup-webdav.json"))
	e.svc.EvaluateSystemAlerts(context.Background())
	if len(e.ports.sysAlerts) != 0 {
		t.Fatalf("没配异地不该告警：%+v", e.ports.sysAlerts)
	}
	if n := len(e.ports.resolved); n != 1 || !slices.Contains(e.ports.resolved[0], "backup_offsite") {
		t.Fatalf("没问题时异地告警应收口：%v", e.ports.resolved)
	}

	cfg := filepath.Join(dir, "backup-webdav.json")
	if err := os.WriteFile(cfg, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := testNow.AddDate(0, 0, -10)
	_ = os.Chtimes(cfg, old, old)
	ok, failed := testNow.AddDate(0, 0, -4), testNow.Add(-time.Hour)
	for name, at := range map[string]time.Time{offsiteOKMarker: ok, offsiteFailedMarker: failed} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, at, at)
	}
	e.ports.resolved = nil
	e.svc.EvaluateSystemAlerts(context.Background())
	if len(e.ports.sysAlerts) != 1 || e.ports.sysAlerts[0].Component != "backup_offsite" || !strings.Contains(e.ports.sysAlerts[0].Message, "连续 4 天没传成") {
		t.Fatalf("配了异地、连续几天没传成应告警：%+v", e.ports.sysAlerts)
	}
	if slices.Contains(e.ports.resolved[0], "backup_offsite") {
		t.Fatal("出问题时不该收口")
	}

	// 空间不足没开始：.space-short 比最新一份新就报 backup_space；其余两项照常收口
	_ = os.Remove(cfg)
	marker := filepath.Join(dir, spaceShortMarker)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(marker, testNow, testNow)
	e.ports.sysAlerts, e.ports.resolved = nil, nil
	e.svc.EvaluateSystemAlerts(context.Background())
	if len(e.ports.sysAlerts) != 1 || e.ports.sysAlerts[0].Component != "backup_space" {
		t.Fatalf("空间不足没开始应告警：%+v", e.ports.sysAlerts)
	}
	if got := e.ports.resolved[0]; !slices.Contains(got, "backup_offsite") || !slices.Contains(got, "backup_size") || slices.Contains(got, "backup_space") {
		t.Fatalf("收口列表：%v", got)
	}
}

func (f *fakePorts) ResolveSystemAlerts(_ context.Context, components []string) (int, error) {
	f.resolved = append(f.resolved, components)
	return len(components), nil
}

func TestComponentNamesCoverAll(t *testing.T) {
	e := newTestEnv()
	st, err := e.svc.loadSystemStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range st.Components {
		if componentNames[c.Key] == "" {
			t.Fatalf("组件 %s 没有中文名", c.Key)
		}
	}
	if len(componentNames) != len(st.Components) {
		t.Fatalf("中文名 %d 个，组件 %d 个", len(componentNames), len(st.Components))
	}
}
