package service

// RolloutInstances（fleet 的节点端收敛要的机器事实）的 PG 集成测试：哪些机器算在役、是否就绪、最近心跳、
// 「启用且因程序原因没起来」的节点数各按什么口径。

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/reqstats"
)

func TestRolloutInstancesPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	mustExec := func(q string, args ...any) {
		t.Helper()
		if err := e.exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	instance := func(serverID, id uuid.UUID, beat *time.Time) {
		t.Helper()
		mustExec(`INSERT INTO server_instances (id, server_id, last_heartbeat_at) VALUES (?, ?, ?)`, id, serverID, beat)
	}
	identity := func(serverID, instanceID uuid.UUID) {
		t.Helper()
		mustExec(`INSERT INTO server_identities
			  (server_id, instance_id, seq, cert_serial, spki_sha256, cert_pem, source, status, activated_at, issued_at, expires_at)
			SELECT ?, ?, coalesce(max(seq), 0) + 1, ?, ?,
			       '-----BEGIN CERTIFICATE-----'||chr(10)||'ZmFrZQ=='||chr(10)||'-----END CERTIFICATE-----',
			       'renew', 'active', now(), now(), now() + interval '30 days'
			  FROM server_identities WHERE server_id = ?`,
			serverID, instanceID, "c"+invRandHex(t, 15), invRandHex(t, 32), serverID)
	}
	revoke := func(instanceID uuid.UUID) {
		t.Helper()
		mustExec(`UPDATE server_identities SET status = 'revoked', revoked_at = now(), revoked_reason = ?
			 WHERE instance_id = ? AND status IN ('active', 'pending')`, identityRevokeReasonInstance, instanceID)
	}

	// 就绪的服务器：主机器（有身份、有心跳）、没有身份记录的机器、吊销后又接入的机器都在役；只剩吊销身份的那台不算
	ready := e.readyServer(t, ctx, "ro-ready")
	beat := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	instance(ready.ID, ready.ID, &beat)
	identity(ready.ID, ready.ID)
	bare, back, gone := uuid.New(), uuid.New(), uuid.New()
	instance(ready.ID, bare, nil)
	instance(ready.ID, back, nil)
	identity(ready.ID, back)
	revoke(back)
	identity(ready.ID, back)
	instance(ready.ID, gone, &beat)
	identity(ready.ID, gone)
	revoke(gone)

	// 草稿服务器的机器在结果里，但不就绪；已删除的服务器整台不在
	draft := e.server(t, ctx, "ro-draft")
	instance(draft.ID, draft.ID, nil)
	deleted := e.server(t, ctx, "ro-deleted")
	instance(deleted.ID, deleted.ID, nil)
	mustExec(`UPDATE servers SET status = 'retired', retired_at = now(), deleted_at = now() WHERE id = ?`, deleted.ID)

	// 就绪服务器名下的节点：只数启用、degraded 或 down、原因以 not_started / config_apply_failed 开头的
	node := func(name string, port int, serving string, runtime, reason *string) {
		t.Helper()
		n := e.ssNode(t, ctx, ready.ID, name, port)
		mustExec(`UPDATE nodes SET serving_status = ?, runtime_status = ?, runtime_reason = ?,
			runtime_state_at = CASE WHEN ?::text IS NULL THEN NULL ELSE now() END WHERE id = ?`, serving, runtime, reason, runtime, n.ID)
	}
	str := func(s string) *string { return &s }
	node("ro-n1", 31001, "active", str("down"), str("not_started: listen tcp :31001"))
	node("ro-n2", 31002, "active", str("degraded"), str("config_apply_failed"))
	node("ro-n3", 31003, "active", str("down"), str("port_in_use"))            // 别的原因
	node("ro-n4", 31004, "active", str("running"), nil)                        // 在跑
	node("ro-n5", 31005, "active", str("running"), str("not_started: 上一次的残留")) // 在跑的不算
	node("ro-n6", 31006, "disabled", str("down"), str("not_started"))          // 没启用
	node("ro-n7", 31007, "active", nil, nil)                                   // 还没上报

	all, err := e.svc.RolloutInstances(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]fleetsvc.RolloutInstance{}
	var order []uuid.UUID
	for _, m := range all {
		if m.ServerID == ready.ID || m.ServerID == draft.ID || m.ServerID == deleted.ID {
			got[m.InstanceID] = m
			order = append(order, m.InstanceID)
		}
	}
	if len(got) != 4 || len(order) != 4 {
		t.Fatalf("应有 4 台在役机器（就绪服务器 3 台、草稿服务器 1 台），实际 %d 台：%+v", len(order), got)
	}
	if _, ok := got[gone]; ok {
		t.Fatal("只剩吊销身份的机器不该在结果里")
	}
	for _, id := range []uuid.UUID{ready.ID, bare, back} {
		m, ok := got[id]
		if !ok || m.ServerID != ready.ID || m.ServerName != ready.Name || !m.Ready || m.FailedNodes != 2 {
			t.Fatalf("就绪服务器的机器 %s 不对：%+v（在结果里=%v）", id, m, ok)
		}
	}
	if m := got[ready.ID]; m.LastSeen == nil || !m.LastSeen.Equal(beat) {
		t.Fatalf("主机器的最近心跳应是 %s：%v", beat, m.LastSeen)
	}
	if m := got[bare]; m.LastSeen != nil {
		t.Fatalf("没心跳过的机器 LastSeen 应为空：%v", m.LastSeen)
	}
	if m := got[draft.ID]; m.Ready || m.FailedNodes != 0 || m.ServerName != draft.Name {
		t.Fatalf("草稿服务器的机器应不就绪、没有起不来的节点：%+v", m)
	}
	// 同一台服务器的机器连在一起，按机器 id
	byServer := map[uuid.UUID][]uuid.UUID{}
	for i, id := range order {
		sid := got[id].ServerID
		if i > 0 && got[order[i-1]].ServerID != sid && len(byServer[sid]) > 0 {
			t.Fatalf("同一台服务器的机器应连在一起：%v", order)
		}
		if n := len(byServer[sid]); n > 0 && byServer[sid][n-1].String() >= id.String() {
			t.Fatalf("同一台服务器下应按机器 id 排：%v", order)
		}
		byServer[sid] = append(byServer[sid], id)
	}
}

// 收敛一拍读事实的 SQL 条数：机器事实 1 条（不逐台查），连同设置、名单、任务共 7 条。
func TestRolloutStatusStatementCountPG(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	sess := e.upgradeSessions(t, ctx)
	upgradeDist(t, e.fleet)
	a := e.readyServer(t, ctx, "rostmt-a")
	b := e.readyServer(t, ctx, "rostmt-b")
	sess.setOnline(a.ID, upgradeOnlineInfo())
	sess.setOnline(b.ID, upgradeOnlineInfo())
	// 用例之间共用一个库：改过的那一行在结束时还原
	t.Cleanup(func() {
		_ = e.exec(context.Background(), `UPDATE fleet_rollout SET mode = 'observe', follow = true, target_manifest_sha = NULL,
			target_version = NULL, target_serial = NULL, target_since = NULL, pilots = '{}'`)
	})
	current := fleetsvc.RolloutTargetCurrent
	if err := e.fleet.UpdateRollout(ctx, fleetsvc.RolloutPatch{Target: &current}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.fleet.RequestUpgrades(ctx, []uuid.UUID{a.ID}, nil); err != nil {
		t.Fatal(err)
	}

	stats := reqstats.New()
	view, err := e.fleet.RolloutStatus(reqstats.With(ctx, stats))
	if err != nil {
		t.Fatal(err)
	}
	// 设置、名单、机器事实、各台最近任务、已下线的机器、对这个目标的任务、最近一次成功升级
	if n := stats.SQLCount(); n != 7 {
		t.Errorf("收敛读一遍事实用了 %d 条 SQL，应是 7 条（与机器数无关）", n)
	}
	decisions := map[uuid.UUID]string{}
	for _, m := range view.Plan.Machines {
		decisions[m.ServerID] = m.Decision
	}
	// a 的任务在途；b 能升，但在途的一台已占满还没有机器稳定时的放量上限，在等
	if view.Config.TargetVersion != "v2026.10.21" || decisions[a.ID] != fleetsvc.RolloutDecisionOpen || decisions[b.ID] != fleetsvc.RolloutDecisionWait {
		t.Fatalf("真服务器事实下的判定不对：目标 %q，a=%s b=%s", view.Config.TargetVersion, decisions[a.ID], decisions[b.ID])
	}
}
