package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

func listHitSvc(mode string) (*Service, *fakeAlerter, *time.Time) {
	s := New(nil, nil, nil)
	al := &fakeAlerter{}
	s.UseAlerter(al)
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.snap.Store(buildSnapshot(model.Settings{Mode: mode}, []model.Rule{rule(KindIP, ActionDeny, ScopeAll, "203.0.113.7")}))
	return s, al, &now
}

// 命中拦截名单的 IP 告警一次：带来源与溯源链接；之后 30 天内再命中只记日志不再告，过了 30 天再出现再告。
func TestListHitAlertsOncePerIPPerQuiet(t *testing.T) {
	ctx := context.Background()
	s, al, now := listHitSvc(ModeEnforce)
	for i := 0; i < 3; i++ {
		if got := s.Check(ctx, ScopeSubscription, "203.0.113.7", "ua", "tok-aaaaaaaaaaaa"); got != DecisionBlock {
			t.Fatalf("应拦截，得到 %s", got)
		}
	}
	s.checkAlerts(ctx)
	if len(al.got) != 1 {
		t.Fatalf("同一 IP 只告一次，得到 %d", len(al.got))
	}
	a := al.got[0]
	if !strings.Contains(a.Detail, "203.0.113.7") || !strings.Contains(a.Detail, "已拦截") || a.Trace != "ip=203.0.113.7" || a.Severity != AlertWarn {
		t.Fatalf("告警内容不对：%+v", a)
	}
	for _, step := range []time.Duration{time.Hour, 24 * time.Hour, 20 * 24 * time.Hour} {
		*now = now.Add(step)
		if got := s.Check(ctx, ScopeSubscription, "203.0.113.7", "ua", "tok-aaaaaaaaaaaa"); got != DecisionBlock {
			t.Fatalf("静默期内照拦，得到 %s", got)
		}
		s.checkAlerts(ctx)
		if len(al.got) != 1 {
			t.Fatalf("30 天内再命中不应再告（过了 %v），得到 %d 条", step, len(al.got))
		}
	}
	*now = now.Add(10 * 24 * time.Hour)
	s.Check(ctx, ScopeSubscription, "203.0.113.7", "ua", "tok-aaaaaaaaaaaa")
	s.checkAlerts(ctx)
	if len(al.got) != 2 || al.got[1].Key == al.got[0].Key {
		t.Fatalf("过了 30 天再出现应再告一次且键不同，得到 %d 条", len(al.got))
	}
}

// 监控模式下命中也告，并写明没拦。
func TestListHitAlertsInMonitorMode(t *testing.T) {
	ctx := context.Background()
	s, al, _ := listHitSvc(ModeMonitor)
	s.Check(ctx, ScopeSubscription, "203.0.113.7", "ua", "")
	s.checkAlerts(ctx)
	if len(al.got) != 1 || !strings.Contains(al.got[0].Detail, "未拦") {
		t.Fatalf("监控模式应告警并写明未拦：%+v", al.got)
	}
}

// 没命中名单、或命中的不是 IP 名单，都不触发这条告警。
func TestListHitIgnoresOtherReasons(t *testing.T) {
	ctx := context.Background()
	s, al, _ := listHitSvc(ModeEnforce)
	s.Check(ctx, ScopeSubscription, "198.51.100.9", "ua", "tok-aaaaaaaaaaaa")
	s.noteListHit(ReasonUADeny, ScopeSubscription, "198.51.100.9", DecisionBlock)
	s.checkAlerts(ctx)
	if len(al.got) != 0 {
		t.Fatalf("不应告警：%+v", al.got)
	}
}

// 一天最多逐个告 listHitDayMax 个来源，超出只发一条汇总。
func TestListHitDayCapSendsOneSummary(t *testing.T) {
	ctx := context.Background()
	s, al, _ := listHitSvc(ModeEnforce)
	for i := 0; i < listHitDayMax+20; i++ {
		s.noteListHit(ReasonIPDeny, ScopeSubscription, fmt.Sprintf("203.0.113.%d", i), DecisionBlock)
	}
	s.checkAlerts(ctx)
	s.checkAlerts(ctx)
	if len(al.got) != listHitDayMax+1 {
		t.Fatalf("应有 %d 条逐个告警加 1 条汇总，得到 %d", listHitDayMax, len(al.got))
	}
	if !strings.Contains(al.got[len(al.got)-1].Title, "很多") {
		t.Fatalf("最后一条应是汇总：%+v", al.got[len(al.got)-1])
	}
}
