package app

import (
	"context"
	"strings"
	"testing"

	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 组件故障进告警中心（真实路径 B4）：真 report + 真 notify + 真库，故障是真的——把 Redis 停掉。
// 一轮评估后出现「系统组件不可用：Redis 缓存」；Redis 恢复后下一轮自动收口；同一天再坏会开新的一条。
// 跑法：PANDORA_TEST_DATABASE_URL=… go test ./internal/app -run TestSystemAlertRealPath
func TestSystemAlertRealPath(t *testing.T) {
	s := newStack(t)
	testkit.Truncate(t, s.db, "admin_alerts")
	ctx := context.Background()
	title := "系统组件不可用：Redis 缓存"

	redisAlerts := func() []notifysvc.AlertView {
		t.Helper()
		page, err := s.svc.notify.ListAlerts(ctx, false, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []notifysvc.AlertView
		for _, a := range page.Items {
			if a.Title == title {
				out = append(out, a)
			}
		}
		return out
	}

	// Redis 好着：不报 Redis
	s.svc.report.EvaluateSystemAlerts(ctx)
	if got := redisAlerts(); len(got) != 0 {
		t.Fatalf("Redis 正常时不该有告警：%+v", got)
	}

	// 停掉 Redis：一轮评估后出现，严重级、来源 system、待处理
	s.mr.Close()
	s.svc.report.EvaluateSystemAlerts(ctx)
	got := redisAlerts()
	if len(got) != 1 || got[0].Source != notifysvc.AlertSourceSystem || got[0].Severity != notifysvc.AlertCritical || got[0].AckedAt != nil {
		t.Fatalf("停掉 Redis 后应有一条待处理的系统告警：%+v", got)
	}
	// 持续不可用只加次数
	s.svc.report.EvaluateSystemAlerts(ctx)
	if got = redisAlerts(); len(got) != 1 || got[0].Hits != 2 {
		t.Fatalf("持续不可用应同一条、次数 2：%+v", got)
	}

	// 恢复：下一轮自动收口
	if err := s.mr.Restart(); err != nil {
		t.Fatal(err)
	}
	s.svc.report.EvaluateSystemAlerts(ctx)
	got = redisAlerts()
	if len(got) != 1 || got[0].AckedAt == nil || !strings.HasSuffix(got[0].Detail, "（已自动恢复）") {
		t.Fatalf("恢复后应自动收口：%+v", got)
	}
	// 收口后再评估不重复加后缀
	s.svc.report.EvaluateSystemAlerts(ctx)
	if got = redisAlerts(); strings.Count(got[0].Detail, "已自动恢复") != 1 {
		t.Fatalf("收口只做一次：%q", got[0].Detail)
	}

	// 同一天再坏：开新的一条待处理
	s.mr.Close()
	s.svc.report.EvaluateSystemAlerts(ctx)
	got = redisAlerts()
	open := 0
	for _, a := range got {
		if a.AckedAt == nil {
			open++
		}
	}
	if len(got) != 2 || open != 1 {
		t.Fatalf("再坏应新开一条：%+v", got)
	}
}
