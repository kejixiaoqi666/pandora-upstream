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

// 能下发、服务器在线、建了超过两天却 48 小时零流量的节点才算；有流量的、刚建的、不在启用权限组里的、服务器失联的都不算。
func TestCheckZeroTrafficNodesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	now := time.Now().UTC()
	before, err := e.svc.CheckZeroTrafficNodes(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	var on, off uuid.UUID
	for _, p := range []struct {
		id     *uuid.UUID
		status string
	}{{&on, "active"}, {&off, "disabled"}} {
		code := poolRandName(t, "zp")
		if err := e.row(ctx, `INSERT INTO node_pools (code, name, status) VALUES (?, ?, ?) RETURNING id`, code, "池 "+code, p.status).Scan(p.id); err != nil {
			t.Fatal(err)
		}
	}
	port := 32000
	node := func(beat, created string, pool uuid.UUID) uuid.UUID {
		t.Helper()
		srv := seedTrafficServer(t, ctx, e)
		e.mustExec(t, ctx, `UPDATE servers SET status = 'ready', last_heartbeat_at = `+beat+` WHERE id = ?`, srv)
		n := seedTrafficNode(t, ctx, e, &srv, "1.00")
		port++
		e.mustExec(t, ctx, `UPDATE nodes SET serving_status = 'active', node_type = 'vless', server_host = 'node.example.test',
		server_port = ?, listen_l4 = 'tcp', protocol_schema_version = 1, created_at = `+created+` WHERE id = ?`, port, n)
		e.mustExec(t, ctx, `INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?)`, n, pool)
		return n
	}
	old := "now() - interval '3 days'"
	silent := node("now()", old, on)
	busy := node("now()", old, on)
	fresh := node("now()", "now() - interval '1 day'", on)
	unpooled := node("now()", old, off)
	lost := node("now() - interval '2 hours'", old, on)
	hour := now.Truncate(time.Hour)
	e.mustExec(t, ctx, `INSERT INTO node_traffic_hourly (node_id, hour_start, upload_bytes, download_bytes) VALUES (?, ?, 10, 20)`, busy, hour)
	// 门槛以外的老流量不算数
	e.mustExec(t, ctx, `INSERT INTO node_traffic_hourly (node_id, hour_start, upload_bytes, download_bytes) VALUES (?, ?, 10, 20)`, silent, hour.Add(-72*time.Hour))

	got, err := e.svc.CheckZeroTrafficNodes(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Count != before.Count+1 {
		t.Fatalf("应只多出 1 个（零流量的老节点）：%+v，之前 %d", got, before.Count)
	}
	for _, id := range []uuid.UUID{busy, fresh, unpooled, lost} {
		if slices.Contains(got.Sample, id.String()) {
			t.Fatalf("%s 不该算：%+v", id, got)
		}
	}
	if before.Count == 0 && !slices.Contains(got.Sample, silent.String()) {
		t.Fatalf("样例应含零流量节点：%+v", got)
	}
	e.mustExec(t, ctx, `INSERT INTO node_traffic_hourly (node_id, hour_start, upload_bytes, download_bytes) VALUES (?, ?, 1, 0)`, silent, hour)
	if got, err = e.svc.CheckZeroTrafficNodes(ctx, now); err != nil || got.Count != before.Count {
		t.Fatalf("有了流量后不该再算：%+v %v", got, err)
	}
}
