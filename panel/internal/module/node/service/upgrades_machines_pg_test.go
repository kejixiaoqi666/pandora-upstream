package service

// 在线升级的多机服务器 PG 集成测试：一台服务器下几台机器各升各的、按机器升级（从 upgrades_pg_test.go 按主题拆出）。

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
)

// 多机服务器（12-10 生产上两台多机服务器的加进来的机器一直停在旧版）：一次发起给每台能升的机器各建一条任务、各发到自己的会话；
// 回报与 Hello 只对账发出它的那台机器的任务；服务器的「最近一次升级」要等几台都成功才算成功，机器列表里各台各显示自己的
func TestRequestUpgradesCoversEveryMachine(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)

	srv := e.readyServer(t, ctx, "multi")
	extra1, extra2 := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	old := strings.Repeat("b", 64)
	machine := func(id uuid.UUID) fleetsvc.SessionUpgradeInfo {
		inf := upgradeOnlineInfo()
		inf.InstanceID = id
		inf.BinarySHA256 = &old
		return inf
	}
	sess.setMachines(srv.ID, machine(srv.ID), machine(extra1), machine(extra2))
	sess.setRefuse(extra2) // 这台的会话排不上命令：记 failed，另外两台照升

	batch, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !batch.Results[0].OK {
		t.Fatalf("有机器排上了就算发起成功: %+v", batch.Results[0])
	}
	jobOf := func(inst uuid.UUID) (id uuid.UUID, status string) {
		t.Helper()
		if err := e.row(ctx, `SELECT id, status FROM server_instance_upgrades WHERE instance_id = ? ORDER BY created_at DESC LIMIT 1`, inst).Scan(&id, &status); err != nil {
			t.Fatalf("机器 %s 没有任务: %v", inst, err)
		}
		return id, status
	}
	jobMain, stMain := jobOf(srv.ID)
	jobX1, stX1 := jobOf(extra1)
	_, stX2 := jobOf(extra2)
	if stMain != fleetsvc.UpgradeSent || stX1 != fleetsvc.UpgradeSent || stX2 != fleetsvc.UpgradeFailed {
		t.Fatalf("各台任务: main=%s extra1=%s extra2=%s", stMain, stX1, stX2)
	}
	sentTo := map[uuid.UUID]uuid.UUID{}
	for _, c := range sess.commands() {
		sentTo[c.instanceID] = c.cmd.JobID
	}
	if len(sentTo) != 2 || sentTo[srv.ID] != jobMain || sentTo[extra1] != jobX1 {
		t.Fatalf("命令应发到各自机器、带各自的任务: %+v", sentTo)
	}

	// 再发起一次：两台有没结束的任务不重发，extra2 上次失败了，这次补上（这回排得上）
	sess.mu.Lock()
	delete(sess.refuse, extra2)
	sess.mu.Unlock()
	if _, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, nil); err != nil {
		t.Fatal(err)
	}
	var open int
	if err := e.row(ctx, `SELECT count(*) FROM server_instance_upgrades WHERE server_id = ? AND status IN ('sent', 'staged')`, srv.ID).Scan(&open); err != nil || open != 3 {
		t.Fatalf("三台各一条没结束的任务，得 %d（%v）", open, err)
	}
	jobX2, _ := jobOf(extra2)

	// extra1 的回报带着主机器的任务 id：不动主机器的任务
	inX1 := withInstance(ctx, extra1)
	if err := e.svc.RecordUpgradeReport(inX1, srv.ID, fleetsvc.UpgradeReport{JobID: jobMain, Phase: fleetsvc.UpgradePhaseFailed, ReasonCode: "apply_failed"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, st := jobOf(srv.ID); st != fleetsvc.UpgradeSent {
		t.Fatalf("别的机器的回报不该改主机器的任务: %s", st)
	}

	// extra1 以新版连上：只有它的任务成功；服务器仍在升级
	var target string
	if err := e.row(ctx, `SELECT target_sha256 FROM server_instance_upgrades WHERE id = ?`, jobX1).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.RecordHello(inX1, srv.ID, Hello{AgentVersion: "v-new", BinarySHA256: target}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, st := jobOf(extra1); st != fleetsvc.UpgradeSucceeded {
		t.Fatalf("extra1 应成功: %s", st)
	}
	if _, st := jobOf(srv.ID); st != fleetsvc.UpgradeSent {
		t.Fatalf("extra1 的 Hello 不该判主机器成功: %s", st)
	}
	got, err := e.svc.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastUpgrade == nil || (got.LastUpgrade.Status != fleetsvc.UpgradeSent && got.LastUpgrade.Status != fleetsvc.UpgradeStaged) {
		t.Fatalf("还有机器在升，服务器应显示升级中: %+v", got.LastUpgrade)
	}
	if got.AgentVersion != nil && *got.AgentVersion == "v-new" {
		t.Fatal("加进来的机器的版本不该写到服务器行上")
	}

	// 主机器与 extra2 也连上：服务器显示成功；机器列表各台显示自己的任务与版本
	for _, inst := range []uuid.UUID{srv.ID, extra2} {
		if err := e.svc.RecordHello(withInstance(ctx, inst), srv.ID, Hello{AgentVersion: "v-new", BinarySHA256: target}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, st := jobOf(extra2); st != fleetsvc.UpgradeSucceeded {
		t.Fatalf("extra2 应成功（任务 %s）: %s", jobX2, st)
	}
	got, err = e.svc.GetServer(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastUpgrade == nil || got.LastUpgrade.Status != fleetsvc.UpgradeSucceeded {
		t.Fatalf("几台都成功后服务器应显示成功: %+v", got.LastUpgrade)
	}
	views, err := e.svc.ServerInstances(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, v := range views {
		if v.LastUpgrade == nil || v.LastUpgrade.Status != fleetsvc.UpgradeSucceeded || v.Version != "v-new" {
			t.Fatalf("机器 %s: version=%q upgrade=%+v", v.ID, v.Version, v.LastUpgrade)
		}
		seen++
	}
	if seen != 3 {
		t.Fatalf("机器列表应有 3 台，得 %d", seen)
	}
}

// 按机器升级：只给选中的那台建任务、发命令，同一服务器下别的旧版机器不动；机器列表逐台给出能不能升
func TestRequestUpgradesMachineFilter(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)

	srv := e.readyServer(t, ctx, "pick")
	extra1, extra2 := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	old := strings.Repeat("b", 64)
	machine := func(id uuid.UUID) fleetsvc.SessionUpgradeInfo {
		inf := upgradeOnlineInfo()
		inf.InstanceID = id
		inf.BinarySHA256 = &old
		return inf
	}
	sess.setMachines(srv.ID, machine(srv.ID), machine(extra1), machine(extra2))

	batch, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, []uuid.UUID{extra1})
	if err != nil {
		t.Fatal(err)
	}
	if !batch.Results[0].OK {
		t.Fatalf("选中的机器排上了就算成功: %+v", batch.Results[0])
	}
	var all, mine int
	if err := e.row(ctx, `SELECT count(*), count(*) FILTER (WHERE instance_id = ? AND status = 'sent') FROM server_instance_upgrades WHERE server_id = ?`,
		extra1, srv.ID).Scan(&all, &mine); err != nil {
		t.Fatal(err)
	}
	if all != 1 || mine != 1 {
		t.Fatalf("只该给 extra1 建一条任务：共 %d 条，extra1 的 %d 条", all, mine)
	}
	cmds := sess.commands()
	if len(cmds) != 1 || cmds[0].instanceID != extra1 {
		t.Fatalf("命令只该发给 extra1: %+v", cmds)
	}

	// 机器列表：extra1 正在升级，主机器与 extra2 还能升
	views, err := e.svc.ServerInstances(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]string{srv.ID: "", extra1: fleetsvc.UpgradeBlockInProgress, extra2: ""}
	for _, v := range views {
		w, ok := want[v.ID]
		if !ok {
			continue
		}
		if v.Upgrade.Reason != w || v.Upgrade.Available != (w == "") || v.Upgrade.TargetVersion == "" {
			t.Fatalf("机器 %s 的能否升级: %+v，期望原因 %q", v.ID, v.Upgrade, w)
		}
		delete(want, v.ID)
	}
	if len(want) != 0 {
		t.Fatalf("机器列表缺了: %v", want)
	}

	// 选的机器不在这台服务器下（或没连着）：这台服务器按没在线会话回，不升任何机器
	batch, err = e.fleet.RequestUpgrades(ctx, []uuid.UUID{srv.ID}, []uuid.UUID{uuid.Must(uuid.NewV7())})
	if err != nil {
		t.Fatal(err)
	}
	if batch.Results[0].OK || batch.Results[0].Reason != fleetsvc.UpgradeBlockNotConnected {
		t.Fatalf("选的机器不在应 not_connected: %+v", batch.Results[0])
	}
	if n := len(sess.commands()); n != 1 {
		t.Fatalf("不该再发命令，共 %d 条", n)
	}
}
