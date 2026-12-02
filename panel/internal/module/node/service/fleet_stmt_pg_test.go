package service

// 拆出 fleet 后，在线升级几条路径每次的 SQL 条数与拆分前相同（拆分前在同一份测试里量得的数钉成断言）。

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/reqstats"
)

func TestFleetStatementCountsPG(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := newFakeUpgradeSessions()
	e.svc.UseSessions(sess)
	upgradeDist(t, e.fleet)
	a := e.readyServer(t, ctx, "stmt-a")
	b := e.readyServer(t, ctx, "stmt-b")
	sess.setOnline(a.ID, upgradeOnlineInfo())
	sess.setOnline(b.ID, upgradeOnlineInfo())
	sqlOf := func(name string, fn func(context.Context) error) int64 {
		t.Helper()
		stats := reqstats.New()
		if err := fn(reqstats.With(ctx, stats)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return stats.SQLCount()
	}
	got := map[string]int64{}
	got["request"] = sqlOf("发起升级", func(c context.Context) error {
		_, err := e.fleet.RequestUpgrades(c, []uuid.UUID{a.ID})
		return err
	})
	job := upgradeJobID(t, e, ctx, a.ID)
	got["report"] = sqlOf("升级回报", func(c context.Context) error {
		return e.svc.RecordUpgradeReport(c, a.ID, fleetsvc.UpgradeReport{JobID: job, Phase: fleetsvc.UpgradePhaseStaged}, time.Now())
	})
	var target string
	if err := e.row(ctx, `SELECT target_sha256 FROM server_upgrades WHERE id = ?`, job).Scan(&target); err != nil {
		t.Fatal(err)
	}
	got["hello"] = sqlOf("建连对账", func(c context.Context) error {
		return e.svc.RecordHello(c, b.ID, Hello{BinarySHA256: target, LastUpgrade: &fleetsvc.UpgradeReport{JobID: uuid.New(), Phase: fleetsvc.UpgradePhaseFailed}}, time.Now())
	})
	got["list"] = sqlOf("服务器列表", func(c context.Context) error {
		_, err := e.svc.ListServers(c, ServerFilter{})
		return err
	})
	got["watch"] = sqlOf("超时巡检", func(c context.Context) error {
		_, err := e.svc.WatchUpgrades(c)
		return err
	})
	want := map[string]int64{"request": 5, "report": 1, "hello": 4, "list": 5, "watch": 1}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s 的 SQL 条数 %d，拆分前是 %d", k, got[k], w)
		}
	}
}
