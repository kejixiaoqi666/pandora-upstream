package service

import (
	"math"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/reqstats"
)

// 一拍心跳（带实例、节点运行状态与机器指标）只发一条 SQL。心跳是面板最高频的写路径，
// 每多一条就是每台机器每 30 秒多一次往返和一次提交；拆回多条语句时这里变红。
func TestRecordHeartbeatIsOneStatementPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	inst := uuid.New()
	e.mustExec(t, ctx, `INSERT INTO server_instances (id, server_id) VALUES (?, ?)`, inst, f.server)

	stats := reqstats.New()
	beatCtx := reqstats.With(withInstance(ctx, inst), stats)
	m := HostMetrics{CPUBp: 100, MemUsedBytes: 1, MemTotalBytes: 2, ProcessRSSBytes: 300 << 20, ProcessCPUBp: 40, ProcessGoroutines: 77}
	nodes := []NodeRuntime{{NodeID: f.n1, Status: RuntimeRunning}, {NodeID: f.n2, Status: RuntimeDegraded, Reason: "port_in_use"}}
	if err := e.svc.RecordHeartbeat(beatCtx, f.server, nodes, &m, e.svc.now()); err != nil {
		t.Fatal(err)
	}
	if got := stats.SQLCount(); got != 1 {
		t.Fatalf("一拍心跳发了 %d 条 SQL，期望 1", got)
	}
	// 落库是全的：实例心跳、实例上的两份运行状态、nodes 上的状态、带机器 id 的指标点
	for q, want := range map[string]int64{
		`SELECT count(*) FROM server_instances WHERE id = '` + inst.String() + `' AND last_heartbeat_at IS NOT NULL`: 1,
		`SELECT count(*) FROM server_instance_nodes WHERE instance_id = '` + inst.String() + `'`:                     2,
		`SELECT count(*) FROM nodes WHERE server_id = '` + f.server.String() + `' AND runtime_status IS NOT NULL`:    2,
		// 指标点记上是哪台机器报的（00227）：几台机器的累计字节分开算发送速率
		`SELECT count(*) FROM node_metrics WHERE server_id = '` + f.server.String() + `' AND cpu_bp = 100 AND instance_id = '` + inst.String() + `'`: 1,
		// 节点端进程自己的三项（00257）
		`SELECT count(*) FROM node_metrics WHERE server_id = '` + f.server.String() + `' AND process_rss_bytes = 314572800 AND process_cpu_bp = 40 AND process_goroutines = 77`: 1,
		`SELECT count(*) FROM servers WHERE id = '` + f.server.String() + `' AND last_heartbeat_at IS NOT NULL`:                                                                 1,
	} {
		if got := e.count(t, ctx, q); got != want {
			t.Fatalf("%s：得 %d，期望 %d", q, got, want)
		}
	}
}

// 指标点原来是单独一条语句、失败只记 WARN；合进整拍后，节点报来的极端值不能撞上 node_metrics 的 CHECK 把服务器心跳一起带挂。
func TestRecordHeartbeatExtremeMetricsKeepBeatPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	m := HostMetrics{
		CPUBp: math.MaxUint32, MemUsedBytes: math.MaxUint64, MemTotalBytes: math.MaxUint64,
		DiskUsedBytes: math.MaxUint64, DiskTotalBytes: math.MaxUint64,
		Load1Cp: math.MaxUint32, Load5Cp: math.MaxUint32, Load15Cp: math.MaxUint32,
		NetRxBytes: math.MaxUint64, NetTxBytes: math.MaxUint64, TCPConns: math.MaxUint32, UptimeSec: math.MaxUint64,
		ProcessCPUBp: math.MaxUint32, ProcessGoroutines: math.MaxUint32,
	}
	nodes := []NodeRuntime{{NodeID: f.n1, Status: RuntimeRunning}}
	if err := e.svc.RecordHeartbeat(ctx, f.server, nodes, &m, e.svc.now()); err != nil {
		t.Fatalf("极端指标值让整拍失败：%v", err)
	}
	for q, want := range map[string]int64{
		`SELECT count(*) FROM servers WHERE id = '` + f.server.String() + `' AND last_heartbeat_at IS NOT NULL`:                1,
		`SELECT count(*) FROM node_metrics WHERE server_id = '` + f.server.String() + `' AND cpu_bp = 10000 AND tcp_conns > 0`: 1,
		// 不带进程内存的（旧节点端、非 Linux）三项都记空，另两项报了什么都不要：撞上同空同有的约束会把整拍带挂
		`SELECT count(*) FROM node_metrics WHERE server_id = '` + f.server.String() + `' AND process_rss_bytes IS NULL AND process_cpu_bp IS NULL AND process_goroutines IS NULL`: 1,
	} {
		if got := e.count(t, ctx, q); got != want {
			t.Fatalf("%s：得 %d，期望 %d", q, got, want)
		}
	}
}
