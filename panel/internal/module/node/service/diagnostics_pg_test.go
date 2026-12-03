package service

import (
	"testing"
	"time"
)

func TestServerDiagnosticsPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	now := time.Now().UTC()
	before, err := e.svc.ServerDiagnostics(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	server := seedTrafficServer(t, ctx, e)
	e.mustExec(t, ctx, `UPDATE servers SET status='draining',last_heartbeat_at=? WHERE id=?`, now.Add(-time.Hour), server)
	got, err := e.svc.ServerDiagnostics(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Draining != before.Draining+1 || got.Stale != before.Stale+1 || got.IdentityLost != before.IdentityLost+1 {
		t.Fatalf("生命周期/观测/身份应分别统计：before=%+v after=%+v", before, got)
	}
	e.mustExec(t, ctx, `UPDATE servers SET status='retired',retired_at=? WHERE id=?`, now, server)
	got, err = e.svc.ServerDiagnostics(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Retired != before.Retired+1 || got.Stale != before.Stale || got.IdentityLost != before.IdentityLost {
		t.Fatalf("退役不再算服务中失联/身份缺失：%+v", got)
	}
}
