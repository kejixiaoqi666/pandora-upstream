package service

import (
	"context"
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
		if out.Updated != 2 || out.TargetInstanceID != target {
			t.Fatalf("结果不对：%+v", out)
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
}
