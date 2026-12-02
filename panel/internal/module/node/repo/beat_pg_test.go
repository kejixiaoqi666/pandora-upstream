package repo

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 一拍心跳一条语句：服务器心跳每拍写并带回上一次的值，实例心跳按粒度写，两份运行状态只在变化时写，指标点同一时刻不重复。
func TestRecordBeatWritesWholeBeatPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	r := New(d)
	srv := sessInsertServer(t, d, ctx)
	n1 := sessInsertNode(t, d, ctx, srv)
	inst := uuid.New()
	if err := d.Conn(ctx).Exec(`INSERT INTO server_instances (id, server_id) VALUES (?, ?)`, inst, srv).Error; err != nil {
		t.Fatal(err)
	}
	const grain = 45 * time.Second
	beat := func(at time.Time, status string, metricAt time.Time, cpu int32) BeatResult {
		t.Helper()
		res, err := r.RecordBeat(ctx, BeatWrite{
			ServerID: srv, InstanceID: inst, At: at, InstanceStaleBefore: at.Add(-grain),
			Rows:   []NodeRuntimeRow{{NodeID: n1, Status: status}},
			Metric: &MetricRow{RecordedAt: metricAt, CPUBp: cpu, MemTotalBytes: 1 << 30},
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	timeOf := func(q string, args ...any) time.Time {
		t.Helper()
		var got time.Time
		if err := d.Conn(ctx).Raw(q, args...).Row().Scan(&got); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return got
	}
	count := func(q string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := d.Conn(ctx).Raw(q, args...).Row().Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	instBeat := func() time.Time {
		return timeOf(`SELECT last_heartbeat_at FROM server_instances WHERE id = ?`, inst)
	}
	instNodeAt := func() time.Time {
		return timeOf(`SELECT runtime_state_at FROM server_instance_nodes WHERE instance_id = ? AND node_id = ?`, inst, n1)
	}

	at1 := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	res := beat(at1, "running", at1, 1234)
	if !res.Found || res.Prev != nil || len(res.Changed) != 1 || res.Changed[0] != n1 {
		t.Fatalf("第一拍：%+v", res)
	}
	sessReadHeartbeat(t, d, ctx, srv, at1)
	if !instBeat().Equal(at1) || !instNodeAt().Equal(at1) {
		t.Fatalf("第一拍应写实例心跳与实例上的运行状态：%v %v", instBeat(), instNodeAt())
	}
	if n := count(`SELECT cpu_bp FROM node_metrics WHERE server_id = ? AND recorded_at = ?`, srv, at1); n != 1234 {
		t.Fatalf("指标点 cpu_bp = %d", n)
	}

	// 30 秒后状态没变、指标点时刻重复：只有服务器心跳前进
	at2 := at1.Add(30 * time.Second)
	res = beat(at2, "running", at1, 9999)
	if !res.Found || res.Prev == nil || !res.Prev.Equal(at1) || len(res.Changed) != 0 {
		t.Fatalf("第二拍：%+v", res)
	}
	sessReadHeartbeat(t, d, ctx, srv, at2)
	if !instBeat().Equal(at1) {
		t.Fatalf("实例心跳还够新不该写，得 %v", instBeat())
	}
	if !instNodeAt().Equal(at1) {
		t.Fatalf("状态没变 runtime_state_at 不该前进，得 %v", instNodeAt())
	}
	if n := count(`SELECT count(*) FROM node_metrics WHERE server_id = ?`, srv); n != 1 {
		t.Fatalf("同一时刻的指标点应丢弃，得 %d 行", n)
	}
	if n := count(`SELECT cpu_bp FROM node_metrics WHERE server_id = ?`, srv); n != 1234 {
		t.Fatalf("已有的指标点不该被改，cpu_bp = %d", n)
	}

	// 再过 30 秒状态变了：两份运行状态都写，实例心跳到粒度也写
	at3 := at1.Add(60 * time.Second)
	res = beat(at3, "down", at3, 50)
	if len(res.Changed) != 1 || res.Changed[0] != n1 || !res.Prev.Equal(at2) {
		t.Fatalf("第三拍：%+v", res)
	}
	if !instBeat().Equal(at3) || !instNodeAt().Equal(at3) {
		t.Fatalf("第三拍应写实例心跳与实例上的运行状态：%v %v", instBeat(), instNodeAt())
	}
	if n := count(`SELECT count(*) FROM server_instance_nodes WHERE instance_id = ? AND runtime_status = 'down'`, inst); n != 1 {
		t.Fatalf("实例上的运行状态应为 down，得 %d 行", n)
	}
	if n := count(`SELECT count(*) FROM node_metrics WHERE server_id = ?`, srv); n != 2 {
		t.Fatalf("应有 2 个指标点，得 %d", n)
	}
}

// 没有实例的会话不写实例的两项；服务器不存在时什么都不写、也不报错（指标点的外键不该让整拍失败）。
func TestRecordBeatWithoutInstanceOrServerPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	r := New(d)
	srv := sessInsertServer(t, d, ctx)
	n1 := sessInsertNode(t, d, ctx, srv)
	at := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)

	res, err := r.RecordBeat(ctx, BeatWrite{ServerID: srv, At: at, InstanceStaleBefore: at, Rows: []NodeRuntimeRow{{NodeID: n1, Status: "running"}}})
	if err != nil || !res.Found || len(res.Changed) != 1 {
		t.Fatalf("没有实例的一拍：%+v %v", res, err)
	}
	var n int64
	if err := d.Conn(ctx).Raw(`SELECT count(*) FROM server_instance_nodes WHERE node_id = ?`, n1).Row().Scan(&n); err != nil || n != 0 {
		t.Fatalf("没有实例不该写 server_instance_nodes：%d %v", n, err)
	}
	if err := d.Conn(ctx).Raw(`SELECT count(*) FROM node_metrics WHERE server_id = ?`, srv).Row().Scan(&n); err != nil || n != 0 {
		t.Fatalf("没带指标不该有指标点：%d %v", n, err)
	}

	missing := uuid.New()
	res, err = r.RecordBeat(ctx, BeatWrite{ServerID: missing, At: at, InstanceStaleBefore: at,
		Rows: []NodeRuntimeRow{{NodeID: n1, Status: "down"}}, Metric: &MetricRow{RecordedAt: at, MemTotalBytes: 1}})
	if err != nil || res.Found || res.Prev != nil || len(res.Changed) != 0 {
		t.Fatalf("服务器不存在：%+v %v", res, err)
	}
	if err := d.Conn(ctx).Raw(`SELECT count(*) FROM nodes WHERE id = ? AND runtime_status = 'running'`, n1).Row().Scan(&n); err != nil || n != 1 {
		t.Fatalf("别的服务器名下的节点不该被改：%d %v", n, err)
	}
}
