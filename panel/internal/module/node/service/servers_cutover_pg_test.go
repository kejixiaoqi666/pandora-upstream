package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// cutoverTarget 建一台属于 serverID 的在线目标实例，并给它一份有效身份。
func (e *invEnv) cutoverTarget(t *testing.T, ctx context.Context, serverID uuid.UUID, online bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	beat := time.Now().UTC()
	if !online {
		beat = beat.Add(-2 * NodeStaleAfter)
	}
	if err := e.exec(ctx, `INSERT INTO server_instances (id, server_id, last_heartbeat_at) VALUES (?, ?, ?)`, id, serverID, beat); err != nil {
		t.Fatalf("插目标实例: %v", err)
	}
	if err := e.exec(ctx, `INSERT INTO server_identities
		  (server_id, instance_id, seq, cert_serial, spki_sha256, cert_pem, source, status, activated_at, issued_at, expires_at)
		SELECT ?, ?, coalesce(max(seq), 0) + 1, ?, ?,
		       '-----BEGIN CERTIFICATE-----'||chr(10)||'ZmFrZQ=='||chr(10)||'-----END CERTIFICATE-----',
		       'renew', 'active', now(), now(), now() + interval '30 days'
		  FROM server_identities WHERE server_id = ?`,
		serverID, id, "b"+invRandHex(t, 15), invRandHex(t, 32), serverID); err != nil {
		t.Fatalf("插目标身份: %v", err)
	}
	return id
}

// cutoverApplied 把目标实例对这台服务器当前期望的全部节点标成已应用。
func (e *invEnv) cutoverApplied(t *testing.T, ctx context.Context, serverID, instanceID uuid.UUID) {
	t.Helper()
	configs, err := e.svc.ServerConfigs(ctx, []uuid.UUID{serverID})
	if err != nil {
		t.Fatal(err)
	}
	if len(configs[serverID]) == 0 {
		t.Fatal("测试夹具应有期望配置")
	}
	for _, doc := range configs[serverID] {
		if err := e.svc.repo.MarkInstanceConfigApplied(ctx, serverID, instanceID, doc.NodeID, doc.SHA256, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
}

// instanceIdentityStatus 读一台机器最近一份身份的状态。
func (e *invEnv) instanceIdentityStatus(t *testing.T, ctx context.Context, instanceID uuid.UUID) string {
	t.Helper()
	var st string
	if err := e.row(ctx, `SELECT status FROM server_identities WHERE instance_id = ? ORDER BY seq DESC LIMIT 1`, instanceID).Scan(&st); err != nil {
		t.Fatalf("读身份: %v", err)
	}
	return st
}

// cutoverTwoNodes 建一台已接入（主实例有效）的就绪服务器、两个在役节点和一台配置已应用的目标机器。
func (e *invEnv) cutoverTwoNodes(t *testing.T, ctx context.Context, name string, port int) (Server, [2]AdminNode, uuid.UUID) {
	t.Helper()
	srv := e.readyServer(t, ctx, name)
	e.enroll(t, ctx, srv.ID)
	var ns [2]AdminNode
	for i := range ns {
		ns[i] = e.ssNode(t, ctx, srv.ID, fmt.Sprintf("n%d", i+1), port+i)
		if _, err := e.svc.ActivateNode(ctx, ns[i].ID, ns[i].RowVersion); err != nil {
			t.Fatal(err)
		}
	}
	srv, _ = e.svc.GetServer(ctx, srv.ID)
	target := e.cutoverTarget(t, ctx, srv.ID, true)
	e.cutoverApplied(t, ctx, srv.ID, target)
	return srv, ns, target
}

func cutoverAll(ns [2]AdminNode) []ServerCutoverNode {
	return []ServerCutoverNode{
		{ID: ns[0].ID, RowVersion: ns[0].RowVersion + 1, FromHost: "203.0.113.10", ToHost: "new-a.example.test"},
		{ID: ns[1].ID, RowVersion: ns[1].RowVersion + 1, FromHost: "203.0.113.10", ToHost: "new-b.example.test"},
	}
}

func TestServerCutoverPG(t *testing.T) {
	t.Run("atomically switches multiple nodes and clears stale facts", func(t *testing.T) {
		e, ctx := newInvEnv(t)
		srv := e.readyServer(t, ctx, "cutover-ok")
		e.enroll(t, ctx, srv.ID)
		n1 := e.ssNode(t, ctx, srv.ID, "n1", 21301)
		n2 := e.ssNode(t, ctx, srv.ID, "n2", 21302)
		for _, n := range []AdminNode{n1, n2} {
			if _, err := e.svc.ActivateNode(ctx, n.ID, n.RowVersion); err != nil {
				t.Fatal(err)
			}
		}
		srv, _ = e.svc.GetServer(ctx, srv.ID)
		target := e.cutoverTarget(t, ctx, srv.ID, true)
		e.cutoverApplied(t, ctx, srv.ID, target)
		if err := e.exec(ctx, `UPDATE nodes SET runtime_status = 'running', runtime_state_at = now(), applied_config_sha256 = repeat('a', 64), applied_config_at = now() WHERE id IN (?, ?)`, n1.ID, n2.ID); err != nil {
			t.Fatal(err)
		}
		out, err := e.svc.CutoverServer(ctx, srv.ID, ServerCutoverInput{
			RowVersion: srv.RowVersion, TargetInstanceID: target, Reason: "旧机器到期换机",
			Nodes: []ServerCutoverNode{
				{ID: n1.ID, RowVersion: n1.RowVersion + 1, FromHost: "203.0.113.10", ToHost: "new-a.example.test"},
				{ID: n2.ID, RowVersion: n2.RowVersion + 1, FromHost: "203.0.113.10", ToHost: "new-b.example.test"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if out.Updated != 2 || out.TargetInstanceID != target || len(out.RevokedInstanceIDs) != 0 {
			t.Fatalf("结果不对：%+v", out)
		}
		// 没勾要吊销的机器：旧机器（主实例）的身份原样有效
		if got := e.instanceIdentityStatus(t, ctx, srv.ID); got != identityActive {
			t.Fatalf("没勾就不该吊销旧机器，身份是 %q", got)
		}
		for id, host := range map[uuid.UUID]string{n1.ID: "new-a.example.test", n2.ID: "new-b.example.test"} {
			n, found, err := e.svc.repo.NodeByID(ctx, id, false)
			if err != nil || !found {
				t.Fatalf("读节点: found=%v err=%v", found, err)
			}
			if nodeStr(n.ServerHost) != host || n.RuntimeStatus != nil || n.AppliedConfigSHA256 != nil {
				t.Fatalf("切换后事实不对：%+v", n)
			}
			states, err := e.svc.repo.InstanceNodeStates(ctx, srv.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, st := range states {
				if st.NodeID == id {
					t.Fatalf("旧实例回执应清空：%+v", st)
				}
			}
		}
	})

	t.Run("rejects stale input without partial writes", func(t *testing.T) {
		e, ctx := newInvEnv(t)
		srv := e.readyServer(t, ctx, "cutover-rollback")
		e.enroll(t, ctx, srv.ID)
		n1 := e.ssNode(t, ctx, srv.ID, "n1", 21311)
		n2 := e.ssNode(t, ctx, srv.ID, "n2", 21312)
		for _, n := range []AdminNode{n1, n2} {
			if _, err := e.svc.ActivateNode(ctx, n.ID, n.RowVersion); err != nil {
				t.Fatal(err)
			}
		}
		srv, _ = e.svc.GetServer(ctx, srv.ID)
		target := e.cutoverTarget(t, ctx, srv.ID, true)
		e.cutoverApplied(t, ctx, srv.ID, target)
		_, err := e.svc.CutoverServer(ctx, srv.ID, ServerCutoverInput{
			RowVersion: srv.RowVersion, TargetInstanceID: target,
			Nodes: []ServerCutoverNode{
				{ID: n1.ID, RowVersion: n1.RowVersion + 1, FromHost: "203.0.113.10", ToHost: "new-a.example.test"},
				{ID: n2.ID, RowVersion: n2.RowVersion, FromHost: "203.0.113.10", ToHost: "new-b.example.test"},
			},
		})
		_ = invWantCode(t, err, errs.Conflict)
		for _, id := range []uuid.UUID{n1.ID, n2.ID} {
			n, _, readErr := e.svc.repo.NodeByID(ctx, id, false)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if nodeStr(n.ServerHost) != "203.0.113.10" {
				t.Fatalf("失败后不应部分切换：%s=%s", id, nodeStr(n.ServerHost))
			}
		}
	})

	t.Run("rejects a changed source host without writing", func(t *testing.T) {
		e, ctx := newInvEnv(t)
		srv := e.readyServer(t, ctx, "cutover-host-changed")
		e.enroll(t, ctx, srv.ID)
		n := e.ssNode(t, ctx, srv.ID, "n", 21316)
		if _, err := e.svc.ActivateNode(ctx, n.ID, n.RowVersion); err != nil {
			t.Fatal(err)
		}
		srv, _ = e.svc.GetServer(ctx, srv.ID)
		target := e.cutoverTarget(t, ctx, srv.ID, true)
		e.cutoverApplied(t, ctx, srv.ID, target)
		_, err := e.svc.CutoverServer(ctx, srv.ID, ServerCutoverInput{
			RowVersion: srv.RowVersion, TargetInstanceID: target,
			Nodes: []ServerCutoverNode{{ID: n.ID, RowVersion: n.RowVersion + 1, FromHost: "changed.example.test", ToHost: "new.example.test"}},
		})
		_ = invWantCode(t, err, errs.Conflict)
		got, _, readErr := e.svc.repo.NodeByID(ctx, n.ID, false)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if nodeStr(got.ServerHost) != "203.0.113.10" {
			t.Fatalf("旧地址不符时不应写入：%s", nodeStr(got.ServerHost))
		}
	})

	t.Run("rejects a node owned by another server", func(t *testing.T) {
		e, ctx := newInvEnv(t)
		source := e.readyServer(t, ctx, "cutover-owner-source")
		other := e.readyServer(t, ctx, "cutover-owner-other")
		e.enroll(t, ctx, source.ID)
		n := e.ssNode(t, ctx, other.ID, "foreign", 21317)
		source, _ = e.svc.GetServer(ctx, source.ID)
		target := e.cutoverTarget(t, ctx, source.ID, true)
		_, err := e.svc.CutoverServer(ctx, source.ID, ServerCutoverInput{
			RowVersion: source.RowVersion, TargetInstanceID: target,
			Nodes: []ServerCutoverNode{{ID: n.ID, RowVersion: n.RowVersion, FromHost: "203.0.113.10", ToHost: "new.example.test"}},
		})
		_ = invWantCode(t, err, errs.Conflict)
		got, _, readErr := e.svc.repo.NodeByID(ctx, n.ID, false)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if got.ServerID == nil || *got.ServerID != other.ID || nodeStr(got.ServerHost) != "203.0.113.10" {
			t.Fatalf("外部节点不应变化：%+v", got)
		}
	})

	t.Run("requires an online target with current config", func(t *testing.T) {
		e, ctx := newInvEnv(t)
		srv := e.readyServer(t, ctx, "cutover-not-ready")
		e.enroll(t, ctx, srv.ID)
		n := e.ssNode(t, ctx, srv.ID, "n", 21321)
		if _, err := e.svc.ActivateNode(ctx, n.ID, n.RowVersion); err != nil {
			t.Fatal(err)
		}
		srv, _ = e.svc.GetServer(ctx, srv.ID)
		target := e.cutoverTarget(t, ctx, srv.ID, false)
		_, err := e.svc.CutoverServer(ctx, srv.ID, ServerCutoverInput{
			RowVersion: srv.RowVersion, TargetInstanceID: target,
			Nodes: []ServerCutoverNode{{ID: n.ID, RowVersion: n.RowVersion + 1, FromHost: "203.0.113.10", ToHost: "new.example.test"}},
		})
		ee := invWantCode(t, err, errs.Conflict)
		if ee.Fields["target_instance_id"] == "" || ee.Fields["config"] == "" {
			t.Fatalf("应同时指出离线与配置未应用：%v", ee.Fields)
		}
	})

	t.Run("revokes only the picked machines in the same transaction", func(t *testing.T) {
		e, ctx := newInvEnv(t)
		srv, ns, target := e.cutoverTwoNodes(t, ctx, "cutover-revoke", 21331)
		bystander := e.cutoverTarget(t, ctx, srv.ID, true)
		out, err := e.svc.CutoverServer(ctx, srv.ID, ServerCutoverInput{
			RowVersion: srv.RowVersion, TargetInstanceID: target, Nodes: cutoverAll(ns),
			RevokeInstanceIDs: []uuid.UUID{srv.ID},
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.RevokedInstanceIDs) != 1 || out.RevokedInstanceIDs[0] != srv.ID {
			t.Fatalf("结果应列出吊销的旧机器：%+v", out)
		}
		for id, want := range map[uuid.UUID]string{srv.ID: "revoked", target: identityActive, bystander: identityActive} {
			if got := e.instanceIdentityStatus(t, ctx, id); got != want {
				t.Fatalf("机器 %s 的身份是 %q，期望 %q", id, got, want)
			}
		}
		var n int
		if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = 'server.instance.revoke' AND resource_id = ?
			AND data->>'instance_id' = ? AND data->>'via' = 'server.cutover' AND data->>'target_instance_id' = ?`,
			srv.ID, srv.ID.String(), target.String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("吊销的那台应写一条审计，得到 %d 条", n)
		}
	})

	t.Run("refuses to revoke the target machine", func(t *testing.T) {
		e, ctx := newInvEnv(t)
		srv, ns, target := e.cutoverTwoNodes(t, ctx, "cutover-revoke-target", 21341)
		_, err := e.svc.CutoverServer(ctx, srv.ID, ServerCutoverInput{
			RowVersion: srv.RowVersion, TargetInstanceID: target, Nodes: cutoverAll(ns),
			RevokeInstanceIDs: []uuid.UUID{target},
		})
		ee := invWantCode(t, err, errs.ValidationFailed)
		if ee.Fields["revoke_instance_ids"] != "不能吊销目标机器" {
			t.Fatalf("应标在 revoke_instance_ids 上：%v", ee.Fields)
		}
		if got := e.instanceIdentityStatus(t, ctx, target); got != identityActive {
			t.Fatalf("目标机器不应被吊销：%q", got)
		}
	})

	t.Run("rolls back the switch when a picked machine cannot be revoked", func(t *testing.T) {
		e, ctx := newInvEnv(t)
		srv, ns, target := e.cutoverTwoNodes(t, ctx, "cutover-revoke-rollback", 21351)
		bare := uuid.New() // 接入过但没有有效身份的机器
		if err := e.exec(ctx, `INSERT INTO server_instances (id, server_id) VALUES (?, ?)`, bare, srv.ID); err != nil {
			t.Fatal(err)
		}
		err := e.invSavepoint(t, ctx, func() error {
			_, err := e.svc.CutoverServer(ctx, srv.ID, ServerCutoverInput{
				RowVersion: srv.RowVersion, TargetInstanceID: target, Nodes: cutoverAll(ns),
				RevokeInstanceIDs: []uuid.UUID{srv.ID, bare},
			})
			return err
		})
		ee := invWantCode(t, err, errs.Conflict)
		if ee.Fields["revoke_instance_ids"] != bare.String() {
			t.Fatalf("应指出吊销不了的那台：%v", ee.Fields)
		}
		if got := e.instanceIdentityStatus(t, ctx, srv.ID); got != identityActive {
			t.Fatalf("整笔回滚后旧机器身份应仍有效：%q", got)
		}
		for _, n := range ns {
			got, _, readErr := e.svc.repo.NodeByID(ctx, n.ID, false)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if nodeStr(got.ServerHost) != "203.0.113.10" {
				t.Fatalf("整笔回滚后地址不应切换：%s", nodeStr(got.ServerHost))
			}
		}
	})
}
