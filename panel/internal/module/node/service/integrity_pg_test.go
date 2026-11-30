package service

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 在用的服务器（ready、有在役节点）超过门槛没心跳才算；刚失联的、只有草稿节点的、维护中的都不算。
func TestCheckLongOfflineServersPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	now := time.Now().UTC() // 心跳写的是库的 now()
	before, err := e.svc.CheckLongOfflineServers(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	port := 31000
	server := func(status, beat string, active bool) uuid.UUID {
		t.Helper()
		id := seedTrafficServer(t, ctx, e)
		e.mustExec(t, ctx, `UPDATE servers SET status = ?, last_heartbeat_at = `+beat+` WHERE id = ?`, status, id)
		n := seedTrafficNode(t, ctx, e, &id, "1.00")
		if active {
			port++
			e.mustExec(t, ctx, `UPDATE nodes SET serving_status = 'active', node_type = 'vless', server_host = 'node.example.test',
			server_port = ?, listen_l4 = 'tcp', protocol_schema_version = 1 WHERE id = ?`, port, n)
		}
		return id
	}
	longGone := server("ready", "now() - interval '2 hours'", true)
	never := server("ready", "NULL", true)
	justLost := server("ready", "now() - interval '5 minutes'", true)
	draftOnly := server("ready", "now() - interval '2 hours'", false)
	maintenance := server("maintenance", "now() - interval '2 hours'", true)

	got, err := e.svc.CheckLongOfflineServers(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Count != before.Count+2 {
		t.Fatalf("应多出 2 台（离线 2 小时的、从没心跳的）：%+v，之前 %d", got, before.Count)
	}
	for _, id := range []uuid.UUID{justLost, draftOnly, maintenance} {
		if slices.Contains(got.Sample, id.String()) {
			t.Fatalf("%s 不该算：%+v", id, got)
		}
	}
	if before.Count == 0 && (!slices.Contains(got.Sample, longGone.String()) || got.Sample[0] != never.String()) {
		t.Fatalf("样例应含两台、从没心跳的排最前：%+v", got)
	}
	e.mustExec(t, ctx, `UPDATE servers SET last_heartbeat_at = now() WHERE id IN (?, ?)`, longGone, never)
	if got, err = e.svc.CheckLongOfflineServers(ctx, now); err != nil || got.Count != before.Count {
		t.Fatalf("恢复心跳后不该再算：%+v %v", got, err)
	}
}

func TestCheckRetiredRuntimePG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	before, err := e.svc.CheckRetiredRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	server := seedTrafficServer(t, ctx, e)
	node := seedTrafficNode(t, ctx, e, &server, "1.00")
	e.mustExec(t, ctx, `UPDATE nodes SET serving_status = 'retired', retired_at = now(), runtime_reason = 'stale' WHERE id = ?`, node)
	got, err := e.svc.CheckRetiredRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Count != before.Count+1 || !slices.Contains(got.Sample, node.String()) {
		t.Fatalf("应查出退役原因残留：%+v", got)
	}
	e.mustExec(t, ctx, `UPDATE nodes SET runtime_reason = NULL, runtime_state_at = NULL WHERE id = ?`, node)
	got, err = e.svc.CheckRetiredRuntime(ctx)
	if err != nil || got.Count != before.Count {
		t.Fatalf("清理后不应报警：%+v %v", got, err)
	}
}
