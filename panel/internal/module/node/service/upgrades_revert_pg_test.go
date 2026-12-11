package service

// 经通道退回上一版的 PG 集成测试（fleet RequestReverts，计划「节点升级重新设计」第 3 步）。

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
)

// 只回这台机器最近一次成功升级之前的那一版、只在 48 小时内、退回过一次就不能再退；节点端不支持的不发
func TestRequestRevertsBackToPreviousVersion(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)

	old, oldVer := strings.Repeat("b", 64), "v-old"
	machine := func(id uuid.UUID, sha string, revert bool) fleetsvc.SessionUpgradeInfo {
		inf := upgradeOnlineInfo()
		inf.InstanceID, inf.RevertV1 = id, revert
		s := sha
		inf.BinarySHA256, inf.AgentVersion = &s, &oldVer
		return inf
	}
	// upgraded 把这台服务器升上去并以新版连上，返回目标摘要
	upgraded := func(srvID uuid.UUID) string {
		t.Helper()
		sess.setMachines(srvID, machine(srvID, old, true))
		if b, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{srvID}, nil); err != nil || !b.Results[0].OK {
			t.Fatalf("升级发起: %+v %v", b, err)
		}
		var target string
		if err := e.row(ctx, `SELECT target_sha256 FROM server_instance_upgrades WHERE instance_id = ? ORDER BY created_at DESC LIMIT 1`, srvID).Scan(&target); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.RecordHello(ctx, srvID, Hello{AgentVersion: "v-new", BinarySHA256: target}, time.Now()); err != nil {
			t.Fatal(err)
		}
		return target
	}
	revert := func(srvID uuid.UUID) fleetsvc.UpgradeResult {
		t.Helper()
		b, err := e.fleet.RequestReverts(ctx, []uuid.UUID{srvID}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return b.Results[0]
	}
	var latestKind, latestStatus, latestTarget, latestVer string
	latest := func(inst uuid.UUID) {
		t.Helper()
		if err := e.row(ctx, `SELECT kind, status, target_sha256, target_version FROM server_instance_upgrades WHERE instance_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, inst).
			Scan(&latestKind, &latestStatus, &latestTarget, &latestVer); err != nil {
			t.Fatal(err)
		}
	}

	srv := e.readyServer(t, ctx, "revert")
	target := upgraded(srv.ID)

	// 会话还报着旧摘要（现在跑的不是那次升级的目标）：不发
	if r := revert(srv.ID); r.OK || r.Reason != fleetsvc.RevertBlockNothing {
		t.Fatalf("现在跑的不是升级目标时不该退回: %+v", r)
	}
	// 新版连着、但节点端没协商 revert_v1：不发
	sess.setMachines(srv.ID, machine(srv.ID, target, false))
	if r := revert(srv.ID); r.OK || r.Reason != fleetsvc.RevertBlockNoSupport {
		t.Fatalf("不支持的节点不该发: %+v", r)
	}
	sess.setMachines(srv.ID, machine(srv.ID, target, true))
	before := len(sess.commands())
	if r := revert(srv.ID); !r.OK {
		t.Fatalf("48 小时内成功升级过、跑着目标版本的应能退回: %+v", r)
	}
	latest(srv.ID)
	if latestKind != "revert" || latestStatus != fleetsvc.UpgradeSent || latestTarget != old || latestVer != oldVer {
		t.Fatalf("退回任务应以升级前的版本为目标: kind=%s status=%s target=%s ver=%s", latestKind, latestStatus, latestTarget, latestVer)
	}
	cmds := sess.commands()
	if len(cmds) != before+1 || !cmds[len(cmds)-1].cmd.Revert || len(cmds[len(cmds)-1].cmd.Manifest) != 0 || cmds[len(cmds)-1].cmd.BinaryURL != "" {
		t.Fatalf("应下发一条带 revert、不带清单与地址的指令: %+v", cmds[len(cmds)-1].cmd)
	}
	if r := revert(srv.ID); r.OK || r.Reason != fleetsvc.UpgradeBlockInProgress {
		t.Fatalf("退回没结束时不该再发: %+v", r)
	}
	var audits int
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = 'server.revert_requested'`).Scan(&audits); err != nil || audits == 0 {
		t.Fatalf("每次退回都要留审计: %d %v", audits, err)
	}

	// 旧版连上：退回任务成功；再退一次不行（最近一次任务已经是退回）
	if err := e.svc.RecordHello(ctx, srv.ID, Hello{AgentVersion: oldVer, BinarySHA256: old}, time.Now()); err != nil {
		t.Fatal(err)
	}
	latest(srv.ID)
	if latestStatus != fleetsvc.UpgradeSucceeded {
		t.Fatalf("旧版连上后退回任务应成功: %s", latestStatus)
	}
	sess.setMachines(srv.ID, machine(srv.ID, old, true))
	if r := revert(srv.ID); r.OK || r.Reason != fleetsvc.RevertBlockNothing {
		t.Fatalf("退回过一次不能再退: %+v", r)
	}

	// 升级结束超过 48 小时：不发
	stale := e.readyServer(t, ctx, "revert-stale")
	staleTarget := upgraded(stale.ID)
	if err := e.exec(ctx, `UPDATE server_instance_upgrades SET created_at = now() - interval '50 hours', sent_at = now() - interval '50 hours',
		deadline_at = now() - interval '49 hours', finished_at = now() - interval '49 hours' WHERE instance_id = ?`, stale.ID); err != nil {
		t.Fatal(err)
	}
	sess.setMachines(stale.ID, machine(stale.ID, staleTarget, true))
	if r := revert(stale.ID); r.OK || r.Reason != fleetsvc.RevertBlockNothing {
		t.Fatalf("超过 48 小时不该退回: %+v", r)
	}
}
