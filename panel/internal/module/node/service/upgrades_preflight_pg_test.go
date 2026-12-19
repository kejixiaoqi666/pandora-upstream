package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
)

func TestPreflightBelongsToOneStream(t *testing.T) {
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	id, ctx := uuid.New(), context.Background()
	open := func() *Session {
		s, err := m.Open(ctx, id, Hello{Features: []string{FeatureUpgradeV1, FeatureUpgradePreflight}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	h := Heartbeat{Preflight: fleetsvc.UpgradePreflight{Process: "clear", Backup: "missing"}}
	s.HandleHeartbeat(ctx, h)
	if got, ok := oneUpgradeSession(m, id); !ok || !got.PreflightV1 || got.Report.Process != "clear" || got.Report.Received.IsZero() {
		t.Fatal(got)
	}
	s.HandleHeartbeat(ctx, Heartbeat{})
	if got, _ := oneUpgradeSession(m, id); got.Report.Process != "" {
		t.Fatal("缺报仍在沿用上一拍")
	}
	s.HandleHeartbeat(ctx, h)
	s.Close(nil)
	other := open()
	defer other.Close(nil)
	if got, ok := oneUpgradeSession(m, id); !ok || !got.Report.Received.IsZero() || m.SendUpgrade(id, id, fleetsvc.UpgradeCommand{SessionID: s.ID(), JobID: uuid.New()}) {
		t.Fatal("自检或任务跨流", got)
	}
}

func TestAutoDeferredOnlyAffectsPlannedMachines(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sessions := e.upgradeSessions(t, ctx)
	target := upgradeDist(t, e.fleet)
	srv := e.readyServer(t, ctx, "auto-window")
	check := func(available, deferred bool, reason string, machines ...fleetsvc.SessionUpgradeInfo) {
		t.Helper()
		sessions.setMachines(srv.ID, machines...)
		got, err := e.svc.GetServer(ctx, srv.ID)
		if err != nil || got.Upgrade.Available != available || got.Upgrade.AutoDeferred != deferred || got.Upgrade.Reason != reason {
			t.Fatalf("%+v %v", got.Upgrade, err)
		}
	}
	legacy := upgradeOnlineInfo()
	legacy.InstanceID = uuid.New()
	si := upgradeOnlineInfo()
	si.InstanceID, si.PreflightV1, si.BinarySHA256 = srv.ID, true, &target
	si.Report = fleetsvc.UpgradePreflight{Process: "clear", Backup: "missing", Received: time.Now(), AutoDeferred: true}
	check(false, false, "up_to_date", si)
	check(true, false, "", si, legacy)
	si.BinarySHA256 = new(strings.Repeat("c", 64))
	check(true, true, "", legacy, si)
	si.Report.Process = "draining"
	check(false, true, "draining", si)
	si.Report.Process, si.Report.AutoDeferred = "clear", false
	check(true, false, "", si)
	si.Report.AutoDeferred = true
	check(true, true, "", si)
	b, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, nil)
	if err != nil || !b.Results[0].OK || len(sessions.commands()) != 1 {
		t.Fatalf("暂缓不应挡手动升级：%+v %v", b, err)
	}
}

func TestPreflightGatesPerMachine(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sessions := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)
	srv := e.readyServer(t, ctx, "preflight")
	extra := uuid.Must(uuid.NewV7())
	ids := []uuid.UUID{srv.ID}
	cur, prev := strings.Repeat("b", 64), strings.Repeat("a", 64)
	si := upgradeOnlineInfo()
	si.PreflightV1, si.RevertV1, si.BinarySHA256, si.InstanceID = true, true, &cur, srv.ID
	sessions.setOnline(srv.ID, si)
	if err := e.exec(ctx, `INSERT INTO server_instance_upgrades
		(server_id,instance_id,target_version,target_serial,target_sha256,from_version,from_sha256,status,created_at,finished_at,deadline_at)
		VALUES (?,?,'v-old',1,?,'v-prev',?,'succeeded',now()-interval '1 hour',now()-interval '50 minutes',now())`, srv.ID, srv.ID, cur, prev); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, tc := range []struct {
		process, backup, sha string
		at                   time.Time
		want, reason         string
	}{
		{"draining", "present", prev, now, "verified", "draining"},
		{"clear", "present", prev, now.Add(-91 * time.Second), "unknown", "preflight_unknown"},
		{"clear", "present", "bad", now, "unknown", "preflight_unknown"},
		{"clear", "checking", "", now, "unknown", "preflight_unknown"},
	} {
		si.Report = fleetsvc.UpgradePreflight{Process: tc.process, Backup: tc.backup, PreviousSHA256: tc.sha, Received: tc.at}
		if tc.sha != "" {
			si.Report.RemainingSec = 3600
		}
		sessions.setOnline(srv.ID, si)
		views, _, err := e.fleet.InstanceUpgradeViews(ctx, fleetsvc.UpgradeServer{ID: srv.ID, Ready: true}, ids)
		v := views[srv.ID]
		if err != nil || v.Available || v.Reason != tc.reason || v.Preflight == nil || v.Preflight.Backup != tc.want {
			t.Fatalf("%+v: %+v %+v %v", tc, v, v.Preflight, err)
		}
		for _, request := range []func(context.Context, []uuid.UUID, []uuid.UUID) (fleetsvc.UpgradeBatch, error){e.fleet.RequestUpgrades, e.fleet.RequestReverts} {
			b, err := request(ctx, ids, nil)
			if err != nil || b.Results[0].OK || b.Results[0].Reason != tc.reason || len(sessions.commands()) != 0 {
				t.Fatalf("%+v: %+v %v", tc, b, err)
			}
		}
	}
	// 文件窗口先到，退回已不可用，但可以正常升；同服务器另一台还在排空，不发给它。
	si.Report = fleetsvc.UpgradePreflight{Process: "clear", Backup: "present", PreviousSHA256: prev, Received: now}
	sessions.setOnline(srv.ID, si)
	if b, err := e.fleet.RequestReverts(ctx, ids, nil); err != nil || b.Results[0].Reason != fleetsvc.RevertBlockNothing {
		t.Fatal(b, err)
	}
	other := si
	other.InstanceID, other.Report.Process = extra, "draining"
	sessions.setMachines(srv.ID, si, other)
	b, err := e.fleet.RequestUpgrades(ctx, ids, nil)
	cmds := sessions.commands()
	if err != nil || !b.Results[0].OK || len(cmds) != 1 || cmds[0].instanceID != srv.ID {
		t.Fatalf("%+v %v: %v", b, err, cmds)
	}
}

// 回退副本无效、对不上、该有却没有：只拦退回，不拦升级。助手换装时总是用现装覆盖 .prev，旧副本好坏不影响这次升级；
// 拦升级的话，旧版节点升级失败一次（.prev 变成与现装相同）就再也升不上修了这个问题的版本（12-16 生产卡住的那台）。
func TestBackupInvalidBlocksRevertNotUpgrade(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sessions := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)
	srv := e.readyServer(t, ctx, "backup-bad")
	ids := []uuid.UUID{srv.ID}
	cur, prev := strings.Repeat("b", 64), strings.Repeat("a", 64)
	si := upgradeOnlineInfo()
	si.PreflightV1, si.RevertV1, si.BinarySHA256, si.InstanceID = true, true, &cur, srv.ID
	sessions.setOnline(srv.ID, si)
	if err := e.exec(ctx, `INSERT INTO server_instance_upgrades
		(server_id,instance_id,target_version,target_serial,target_sha256,from_version,from_sha256,status,created_at,finished_at,deadline_at)
		VALUES (?,?,'v-old',1,?,'v-prev',?,'succeeded',now()-interval '1 hour',now()-interval '50 minutes',now())`, srv.ID, srv.ID, cur, prev); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ backup, sha, want string }{
		{"invalid", "", "invalid"},
		{"present", cur, "invalid"}, // 副本与现装相同
		{"present", strings.Repeat("d", 64), "mismatch"},
		{"missing", "", "missing"},
	} {
		si.Report = fleetsvc.UpgradePreflight{Process: "clear", Backup: tc.backup, PreviousSHA256: tc.sha, Received: time.Now()}
		if tc.sha != "" {
			si.Report.RemainingSec = 3600
		}
		sessions.setOnline(srv.ID, si)
		views, _, err := e.fleet.InstanceUpgradeViews(ctx, fleetsvc.UpgradeServer{ID: srv.ID, Ready: true}, ids)
		v := views[srv.ID]
		if err != nil || !v.Available || v.Reason != "" || v.Preflight == nil || v.Preflight.Backup != tc.want {
			t.Fatalf("%+v：应能升级、副本状态照实给：%+v %+v %v", tc, v, v.Preflight, err)
		}
		b, err := e.fleet.RequestReverts(ctx, ids, nil)
		if err != nil || b.Results[0].OK || b.Results[0].Reason != fleetsvc.RevertBlockBackupInvalid || len(sessions.commands()) != 0 {
			t.Fatalf("%+v：退回应被拦成 backup_invalid：%+v %v", tc, b, err)
		}
	}
	b, err := e.fleet.RequestUpgrades(ctx, ids, nil)
	if cmds := sessions.commands(); err != nil || !b.Results[0].OK || len(cmds) != 1 || cmds[0].instanceID != srv.ID {
		t.Fatalf("副本无效不该挡升级：%+v %v：%v", b, err, cmds)
	}
}
