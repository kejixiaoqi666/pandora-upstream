package service

import (
	"context"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/integrity"
)

// SetIntegrityAck 照 repo 的 SQL：确认到这一行此刻的违例数与样例，或清掉确认。
func (f *fakeStore) SetIntegrityAck(_ context.Context, code string, at *time.Time) error {
	if err := f.err("SetIntegrityAck"); err != nil {
		return err
	}
	c := f.integrity[code]
	if at == nil {
		c.AckedCount, c.AckedSample, c.AckedAt = 0, "[]", nil
	} else {
		c.AckedCount, c.AckedSample, c.AckedAt = c.Count, c.Sample, at
	}
	f.integrity[code] = c
	return nil
}

func errCode(err error) errs.Code {
	if e := errs.As(err); e != nil {
		return e.Code
	}
	return ""
}

// 确认之后：没超出确认范围的结果不告警、确认留着；冒出确认时没有的样例就清掉确认并照规则告警
func TestIntegrityAckSuppressesUntilWorse(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()
	e.ports.noGroup = true // 先不发，让 alerted_count 停在 0，才看得出「已确认」压住了告警
	e.ports.checks["CheckLongOfflineServers"] = integrity.Result{Count: 2, Sample: []string{"s1", "s2"}}
	runIntegrity(t, e, testNow)

	if err := e.svc.AckIntegrity(ctx, CheckServerOfflineLong); err != nil {
		t.Fatal(err)
	}
	row := e.store.integrity[CheckServerOfflineLong]
	if row.AckedAt == nil || row.AckedCount != 2 || row.AckedSample != `["s1","s2"]` {
		t.Fatalf("确认后的行 %+v", row)
	}
	if len(e.audit.events) != 1 || e.audit.events[0].Action != ActionIntegrityAck || e.audit.events[0].Data["code"] != CheckServerOfflineLong {
		t.Fatalf("确认应审计一条 %+v", e.audit.events)
	}

	// 群组配好、结果不变：不发，确认留着
	e.ports.noGroup = false
	runIntegrity(t, e, testNow.Add(30*time.Minute))
	if len(e.ports.alerts) != 0 || e.store.integrity[CheckServerOfflineLong].AckedAt == nil {
		t.Fatalf("没超出范围不该告警、确认应留着 alerts=%+v row=%+v", e.ports.alerts, e.store.integrity[CheckServerOfflineLong])
	}
	// 变少：还在范围里
	e.ports.checks["CheckLongOfflineServers"] = integrity.Result{Count: 1, Sample: []string{"s2"}}
	runIntegrity(t, e, testNow.Add(time.Hour))
	if items, _ := e.svc.integrityItems(ctx); !ackedIn(items, CheckServerOfflineLong) || len(e.ports.alerts) != 0 {
		t.Fatalf("变少应仍是已确认 items=%+v alerts=%d", items, len(e.ports.alerts))
	}
	// 数没变多但换了一台（确认时没有的样例）：清掉确认，按规则告警
	e.ports.checks["CheckLongOfflineServers"] = integrity.Result{Count: 1, Sample: []string{"s9"}}
	runIntegrity(t, e, testNow.Add(90*time.Minute))
	if row := e.store.integrity[CheckServerOfflineLong]; row.AckedAt != nil || row.AckedCount != 0 || row.AckedSample != "" {
		t.Fatalf("超出范围应清掉确认 %+v", row)
	}
	if len(e.ports.alerts) != 1 || e.ports.alerts[0].Code != CheckServerOfflineLong {
		t.Fatalf("清掉确认后应照规则告警 %+v", e.ports.alerts)
	}
}

func ackedIn(items []IntegrityItem, code string) bool {
	for _, it := range items {
		if it.Code == code {
			return it.AckedAt != nil
		}
	}
	return false
}

// 数变多清掉确认；回到 0 也清掉
func TestIntegrityAckClearedOnMoreOrZero(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()
	e.ports.checks["CheckPlanNameTraffic"] = integrity.Result{Count: 2, Sample: []string{"p1", "p2"}}
	runIntegrity(t, e, testNow)
	if err := e.svc.AckIntegrity(ctx, CheckPlanNameTraffic); err != nil {
		t.Fatal(err)
	}
	e.ports.checks["CheckPlanNameTraffic"] = integrity.Result{Count: 3, Sample: []string{"p1", "p2"}}
	runIntegrity(t, e, testNow.Add(30*time.Minute))
	if e.store.integrity[CheckPlanNameTraffic].AckedAt != nil || len(e.ports.alerts) != 2 {
		t.Fatalf("变多应清掉确认并再告警 row=%+v alerts=%d", e.store.integrity[CheckPlanNameTraffic], len(e.ports.alerts))
	}

	if err := e.svc.AckIntegrity(ctx, CheckPlanNameTraffic); err != nil {
		t.Fatal(err)
	}
	e.ports.checks["CheckPlanNameTraffic"] = integrity.Result{Sample: []string{}}
	runIntegrity(t, e, testNow.Add(time.Hour))
	if row := e.store.integrity[CheckPlanNameTraffic]; row.AckedAt != nil || row.AckedCount != 0 {
		t.Fatalf("回到 0 应清掉确认 %+v", row)
	}
}

// 不认识的代号 404；没有违例 409；重复确认、取消没确认的都不写不审计；取消确认审计一条
func TestIntegrityAckEdges(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()
	if err := e.svc.AckIntegrity(ctx, "no_such_check"); errCode(err) != errs.NotFound {
		t.Fatalf("不认识的代号应 404 err=%v", err)
	}
	if err := e.svc.AckIntegrity(ctx, CheckLedgerDrift); errCode(err) != errs.Conflict {
		t.Fatalf("还没跑过应 409 err=%v", err)
	}
	runIntegrity(t, e, testNow)
	if err := e.svc.AckIntegrity(ctx, CheckLedgerDrift); errCode(err) != errs.Conflict {
		t.Fatalf("没有违例应 409 err=%v", err)
	}
	if err := e.svc.UnackIntegrity(ctx, CheckLedgerDrift); err != nil || len(e.audit.events) != 0 {
		t.Fatalf("取消没确认的应不写不审计 err=%v events=%d", err, len(e.audit.events))
	}

	e.ports.checks["CheckDrift"] = integrity.Result{Count: 1, Sample: []string{"a"}}
	runIntegrity(t, e, testNow.Add(30*time.Minute))
	_ = e.svc.AckIntegrity(ctx, CheckLedgerDrift)
	first := *e.store.integrity[CheckLedgerDrift].AckedAt
	e.svc.now = func() time.Time { return testNow.Add(time.Hour) }
	if err := e.svc.AckIntegrity(ctx, CheckLedgerDrift); err != nil || len(e.audit.events) != 1 || !e.store.integrity[CheckLedgerDrift].AckedAt.Equal(first) {
		t.Fatalf("重复确认应不重写不重复审计 err=%v events=%d", err, len(e.audit.events))
	}
	if err := e.svc.UnackIntegrity(ctx, CheckLedgerDrift); err != nil {
		t.Fatal(err)
	}
	if e.store.integrity[CheckLedgerDrift].AckedAt != nil || len(e.audit.events) != 2 || e.audit.events[1].Action != ActionIntegrityUnack {
		t.Fatalf("取消确认 row=%+v events=%+v", e.store.integrity[CheckLedgerDrift], e.audit.events)
	}
}
