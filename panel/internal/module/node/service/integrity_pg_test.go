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

// 在役节点长时间零流量：能下发、在启用的权限组里、服务器 30 分钟内有心跳、建满 48 小时、近 48 小时上下行合计为 0 才算。
// 各条件都取边界两侧：建了 48 小时算、47 小时不算；心跳 29 分钟前算、31 分钟前不算；草稿节点、只在停用权限组里的不算；
// 48 小时以前的流量不算数，窗口里有一个字节就不算。
func TestCheckZeroTrafficNodesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	now := time.Now().UTC() // 建时与心跳写的是库的 now()（事务开始的时刻），比它早一点：边界两侧各留出余量
	before, err := e.svc.CheckZeroTrafficNodes(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	pool := func(status string) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		code := poolRandName(t, "zp")
		if err := e.row(ctx, `INSERT INTO node_pools (code, name, status) VALUES (?, ?, ?) RETURNING id`, code, "池 "+code, status).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	on, off := pool("active"), pool("disabled")
	port := 32000
	node := func(beat, created string, active bool, pools ...uuid.UUID) uuid.UUID {
		t.Helper()
		srv := seedTrafficServer(t, ctx, e)
		e.mustExec(t, ctx, `UPDATE servers SET status = 'ready', last_heartbeat_at = `+beat+` WHERE id = ?`, srv)
		n := seedTrafficNode(t, ctx, e, &srv, "1.00")
		port++
		state := "draft"
		if active {
			state = "active"
		}
		e.mustExec(t, ctx, `UPDATE nodes SET serving_status = ?, node_type = 'vless', server_host = 'node.example.test',
		server_port = ?, listen_l4 = 'tcp', protocol_schema_version = 1, created_at = `+created+` WHERE id = ?`, state, port, n)
		for _, p := range pools {
			e.mustExec(t, ctx, `INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?)`, n, p)
		}
		return n
	}
	const (
		beatFresh = "now() - interval '29 minutes'"
		beatStale = "now() - interval '31 minutes'"
		age48     = "now() - interval '48 hours'"
		age47     = "now() - interval '47 hours'"
	)
	silent := node(beatFresh, age48, true, on)          // 算
	silentBoth := node(beatFresh, age48, true, off, on) // 停用池之外还在启用池里：算
	busy := node(beatFresh, age48, true, on)
	young := node(beatFresh, age47, true, on)
	staleBeat := node(beatStale, age48, true, on)
	draft := node(beatFresh, age48, false, on)
	offOnly := node(beatFresh, age48, true, off)
	unpooled := node(beatFresh, age48, true)
	hourly := `INSERT INTO node_traffic_hourly (node_id, hour_start, upload_bytes, download_bytes) VALUES (?, ?, ?, ?)`
	e.mustExec(t, ctx, hourly, busy, now.Truncate(time.Hour), 0, 1)
	e.mustExec(t, ctx, hourly, silent, now.Add(-ZeroTrafficAlertAfter-2*time.Hour).Truncate(time.Hour), 10, 20) // 窗口以前的不算数

	got, err := e.svc.CheckZeroTrafficNodes(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Count != before.Count+2 {
		t.Fatalf("应只多出 2 个（两个零流量的老节点）：%+v，之前 %d", got, before.Count)
	}
	for _, id := range []uuid.UUID{busy, young, staleBeat, draft, offOnly, unpooled} {
		if slices.Contains(got.Sample, id.String()) {
			t.Fatalf("%s 不该算：%+v", id, got)
		}
	}
	if before.Count == 0 && !slices.Equal(got.Sample, []string{silentBoth.String(), silent.String()}) {
		t.Fatalf("样例应是两个零流量节点、新的在前：%+v", got)
	}

	// 窗口最早的那个小时桶里有流量也算有流量（窗口按整点往前放，宁可少报）
	e.mustExec(t, ctx, hourly, silent, now.Add(-ZeroTrafficAlertAfter).Truncate(time.Hour), 1, 0)
	if got, err = e.svc.CheckZeroTrafficNodes(ctx, now); err != nil || got.Count != before.Count+1 || slices.Contains(got.Sample, silent.String()) {
		t.Fatalf("有了流量后不该再算：%+v %v", got, err)
	}
}
