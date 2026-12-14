package service

// 节点以 draining 推迟升级（上一代还在排空连接，这次没执行）的 PG 集成测试。

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
)

// 两台机器都曾升成旧版；这次一台升成、另一台被 draining 推迟：服务器的最近一次升级不能汇总成成功。
// 同一台被推迟过，退回资格仍按最近一次真正执行的成功升级算。
func TestUpgradeDrainingVisibleAndKeepsRevert(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)

	srv := e.readyServer(t, ctx, "draining")
	extra := uuid.Must(uuid.NewV7())
	old, prev := strings.Repeat("b", 64), strings.Repeat("a", 64)
	oldVer := "v-old"
	machine := func(id uuid.UUID) fleetsvc.SessionUpgradeInfo {
		inf := upgradeOnlineInfo()
		inf.InstanceID, inf.RevertV1 = id, true
		inf.BinarySHA256, inf.AgentVersion = &old, &oldVer
		return inf
	}
	sess.setMachines(srv.ID, machine(srv.ID), machine(extra))
	// 一小时前两台都成功升到 v-old（从 prev 升上来）
	for _, inst := range []uuid.UUID{srv.ID, extra} {
		if err := e.exec(ctx, `INSERT INTO server_instance_upgrades
			(server_id, instance_id, target_version, target_serial, target_sha256, from_version, from_sha256, status, created_at, finished_at, deadline_at)
			VALUES (?, ?, 'v-old', 1, ?, 'v-prev', ?, 'succeeded', now() - interval '1 hour', now() - interval '50 minutes', now())`,
			srv.ID, inst, old, prev); err != nil {
			t.Fatal(err)
		}
	}

	if b, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, nil); err != nil || !b.Results[0].OK {
		t.Fatalf("发起: %+v %v", b, err)
	}
	var jobX uuid.UUID
	var target string
	if err := e.row(ctx, `SELECT id, target_sha256 FROM server_instance_upgrades WHERE instance_id = ? ORDER BY created_at DESC LIMIT 1`, extra).Scan(&jobX, &target); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecordHello(ctx, srv.ID, Hello{AgentVersion: "v-new", BinarySHA256: target}, time.Now()); err != nil {
		t.Fatal(err)
	}
	draining := fleetsvc.UpgradeReport{JobID: jobX, Phase: fleetsvc.UpgradePhaseFailed, ReasonCode: "draining", Detail: "上一代进程还在排空连接，推迟这次升级"}
	if err := e.svc.RecordUpgradeReport(withInstance(ctx, extra), srv.ID, draining, time.Now()); err != nil {
		t.Fatal(err)
	}

	got, err := e.svc.GetServer(ctx, srv.ID)
	if err != nil || got.LastUpgrade == nil {
		t.Fatalf("读最近一次升级：%v %+v", err, got)
	}
	if j := got.LastUpgrade; j.Status != fleetsvc.UpgradeFailed || j.ReasonCode == nil || *j.ReasonCode != "draining" {
		t.Fatalf("一台被推迟时服务器不能汇总成成功：%+v", j)
	}

	// 被推迟的那台仍跑着 v-old：退回资格看 v-old 那次成功升级，能退回 v-prev
	b, err := e.fleet.RequestReverts(ctx, []uuid.UUID{srv.ID}, []uuid.UUID{extra})
	if err != nil {
		t.Fatal(err)
	}
	if !b.Results[0].OK {
		t.Fatalf("推迟过一次不该遮掉可退回的成功升级：%+v", b.Results[0])
	}
	var tgt string
	if err := e.row(ctx, `SELECT target_sha256 FROM server_instance_upgrades WHERE instance_id = ? AND kind = 'revert'`, extra).Scan(&tgt); err != nil || tgt != prev {
		t.Fatalf("应退回到 v-prev：%q %v", tgt, err)
	}
}
