package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/access/repo"
)

var healthNow = time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)

func status(id uuid.UUID, age time.Duration, lostDisk, writeErrors int64) repo.StatusRow {
	return repo.StatusRow{ServerID: id, ReportedAt: healthNow.Add(-age), LostDisk: lostDisk, WriteErrors: writeErrors}
}

// 正常上报、没丢东西：不告警；超过 6 小时没上报：提醒；超过 7 天：当作已下线不再提醒；记不全：提醒。
func TestHealthAlerts(t *testing.T) {
	ok, stale, gone, lossy := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	got := healthAlerts([]repo.StatusRow{
		status(ok, 10*time.Minute, 0, 0),
		status(stale, 7*time.Hour, 0, 0),
		status(gone, 8*24*time.Hour, 5, 5),
		status(lossy, 20*time.Minute, 40, 2),
	}, healthNow)
	if len(got) != 2 {
		t.Fatalf("应有 2 条告警（久未上报、记不全），得 %d：%+v", len(got), got)
	}
	byServer := map[uuid.UUID]alertSpec{}
	for _, a := range got {
		byServer[a.serverID] = a
	}
	if a, found := byServer[stale]; !found || a.Title != "节点访问留证很久没有上报" {
		t.Fatalf("久未上报没有告警：%+v", byServer)
	}
	if a, found := byServer[lossy]; !found || a.Title != "节点访问留证记不全" {
		t.Fatalf("记不全没有告警：%+v", byServer)
	}
	if _, found := byServer[gone]; found {
		t.Fatal("超过 7 天没上报的不应再提醒")
	}
}

// 去重键：同一次事件不变，事件变了（又上报过一次后再停、丢的数变了）就变。
func TestHealthAlertKeys(t *testing.T) {
	id := uuid.New()
	a := healthAlerts([]repo.StatusRow{status(id, 7*time.Hour, 0, 0)}, healthNow)
	b := healthAlerts([]repo.StatusRow{status(id, 7*time.Hour, 0, 0)}, healthNow.Add(time.Minute))
	if a[0].Key != b[0].Key {
		t.Fatal("同一次久未上报，键应稳定")
	}
	c := healthAlerts([]repo.StatusRow{{ServerID: id, ReportedAt: healthNow.Add(-8 * time.Hour)}}, healthNow)
	if a[0].Key == c[0].Key {
		t.Fatal("最近一次上报时间变了，应是新的一次事件")
	}
	l1 := healthAlerts([]repo.StatusRow{status(id, time.Minute, 1, 0)}, healthNow)
	l2 := healthAlerts([]repo.StatusRow{status(id, time.Minute, 2, 0)}, healthNow)
	if l1[0].Key == l2[0].Key {
		t.Fatal("丢的条数变了，键应不同")
	}
}

type fakeSender struct{ got []Alert }

func (f *fakeSender) NotifyAdmins(_ context.Context, a Alert) (bool, error) {
	f.got = append(f.got, a)
	return true, nil
}

type fakeNames map[uuid.UUID]string

func (f fakeNames) ServerNames(_ context.Context, _ []uuid.UUID) (map[uuid.UUID]string, error) {
	return f, nil
}

// 没装配端口：什么都不做；装配后服务器名写进告警，查不到名字时退回 id 前 8 位。
func TestEvaluateHealthPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	if res, err := e.svc.EvaluateHealth(ctx); err != nil || res.Raised != 0 {
		t.Fatalf("没装配端口应什么都不做：%+v %v", res, err)
	}
	e.svc.now = func() time.Time { return healthNow }
	if err := e.svc.repo.UpsertStatus(ctx, repo.StatusRow{ServerID: server, ReportedAt: healthNow.Add(-9 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{}
	e.svc.UseHealthAlerts(sender, fakeNames{server: "测试机甲"})
	res, err := e.svc.EvaluateHealth(ctx)
	if err != nil || res.Raised != 1 || res.Sent != 1 || len(sender.got) != 1 {
		t.Fatalf("应发出 1 条：%+v %v %+v", res, err, sender.got)
	}
	if sender.got[0].Server != "测试机甲" {
		t.Fatalf("服务器名没写进去：%+v", sender.got[0])
	}
	sender.got = nil
	e.svc.UseHealthAlerts(sender, fakeNames{})
	if _, err := e.svc.EvaluateHealth(ctx); err != nil || len(sender.got) != 1 || sender.got[0].Server != server.String()[:8] {
		t.Fatalf("查不到名字应退回 id 前 8 位：%+v %v", sender.got, err)
	}
}

// CurrentIssues 与告警同一套判断：久未上报算 Stale，名字端口没装配退回 id 前 8 位。
func TestCurrentIssuesPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	e.svc.now = func() time.Time { return healthNow }
	if err := e.svc.repo.UpsertStatus(ctx, repo.StatusRow{ServerID: server, ReportedAt: healthNow.Add(-9 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.CurrentIssues(ctx)
	if err != nil || len(got) != 1 || !got[0].Stale || got[0].Server != server.String()[:8] {
		t.Fatalf("无名字端口：%+v %v", got, err)
	}
	e.svc.UseHealthAlerts(&fakeSender{}, fakeNames{server: "测试机甲"})
	got, err = e.svc.CurrentIssues(ctx)
	if err != nil || len(got) != 1 || got[0].Server != "测试机甲" {
		t.Fatalf("有名字端口：%+v %v", got, err)
	}
}

// 开关关着时节点本就不上报：9 小时没上报既不发告警，也不进系统状态；读开关出错原样返回。
func TestHealthSilentWhenSwitchOffPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	e.svc.now = func() time.Time { return healthNow }
	if err := e.svc.repo.UpsertStatus(ctx, repo.StatusRow{ServerID: server, ReportedAt: healthNow.Add(-9 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{}
	e.svc.UseHealthAlerts(sender, fakeNames{server: "测试机甲"})
	e.svc.UseSwitches(fixedSwitch(false))
	if res, err := e.svc.EvaluateHealth(ctx); err != nil || res.Raised != 0 || len(sender.got) != 0 {
		t.Fatalf("关着不应告警：%+v %v %+v", res, err, sender.got)
	}
	if got, err := e.svc.CurrentIssues(ctx); err != nil || len(got) != 0 {
		t.Fatalf("关着不应有健康问题：%+v %v", got, err)
	}
	e.svc.UseSwitches(&recordingSwitch{on: true, err: errors.New("boom")})
	if _, err := e.svc.EvaluateHealth(ctx); err == nil {
		t.Fatal("读开关出错应返回错误")
	}
	if _, err := e.svc.CurrentIssues(ctx); err == nil {
		t.Fatal("读开关出错应返回错误")
	}
}
