package repo

import (
	"context"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 合成一条语句后写入语义与原来的 5 条语句相同：
//   - 服务器心跳是「最后写入为准」（不取较大值），带回写之前的值；
//   - 实例心跳只在库里的值早于粒度时写，早到的旧拍不会把它往回拨；
//   - server_instance_nodes 的冲突只改运行状态三列，配置回执的列原样保留；原样重报不前进 runtime_state_at；
//   - 占用节点 id 只保留同一台服务器上未删除的节点。
func TestRecordBeatKeepsWriteSemanticsPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	r := New(d)
	srv := sessInsertServer(t, d, ctx)
	n1 := sessInsertNode(t, d, ctx, srv)
	n2 := sessInsertNode(t, d, ctx, srv)
	other := sessInsertNode(t, d, ctx, sessInsertServer(t, d, ctx))
	inst := uuid.New()
	if err := d.Conn(ctx).Exec(`INSERT INTO server_instances (id, server_id) VALUES (?, ?)`, inst, srv).Error; err != nil {
		t.Fatal(err)
	}
	const grain = 45 * time.Second
	at1 := time.Date(2026, 3, 3, 10, 0, 0, 0, time.UTC)
	if err := r.MarkInstanceConfigApplied(ctx, srv, inst, n1, sessSHA('a'), at1.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	reason := "port_in_use"
	beat := func(at time.Time, rows []NodeRuntimeRow) BeatResult {
		t.Helper()
		res, err := r.RecordBeat(ctx, BeatWrite{ServerID: srv, InstanceID: inst, At: at, InstanceStaleBefore: at.Add(-grain), Rows: rows})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	rows := []NodeRuntimeRow{
		{NodeID: n1, Status: "degraded", Reason: &reason, ReasonNodeID: &n2},
		{NodeID: n2, Status: "degraded", Reason: &reason, ReasonNodeID: &other},
	}
	if res := beat(at1, rows); len(res.Changed) != 2 {
		t.Fatalf("第一拍应改两个节点：%+v", res)
	}
	var sha string
	var stateAt time.Time
	if err := d.Conn(ctx).Raw(`SELECT applied_config_sha256, runtime_state_at FROM server_instance_nodes WHERE instance_id = ? AND node_id = ?`,
		inst, n1).Row().Scan(&sha, &stateAt); err != nil {
		t.Fatal(err)
	}
	if sha != sessSHA('a') || !stateAt.Equal(at1) {
		t.Fatalf("冲突时配置回执应保留、运行状态应写：sha=%s state_at=%v", sha, stateAt)
	}
	var sameSrv, crossSrv *uuid.UUID
	if err := d.Conn(ctx).Raw(`SELECT runtime_reason_node_id FROM nodes WHERE id = ?`, n1).Row().Scan(&sameSrv); err != nil {
		t.Fatal(err)
	}
	if err := d.Conn(ctx).Raw(`SELECT runtime_reason_node_id FROM nodes WHERE id = ?`, n2).Row().Scan(&crossSrv); err != nil {
		t.Fatal(err)
	}
	if sameSrv == nil || *sameSrv != n2 || crossSrv != nil {
		t.Fatalf("占用节点只留同一台服务器上的：%v %v", sameSrv, crossSrv)
	}

	// 5 秒后原样重报：没有节点算变化，两份 runtime_state_at 都不动，实例心跳不动，服务器心跳照写
	at2 := at1.Add(5 * time.Second)
	if res := beat(at2, rows); len(res.Changed) != 0 || res.Prev == nil || !res.Prev.Equal(at1) {
		t.Fatalf("原样重报：%+v", res)
	}
	var nodeAt, instNodeAt time.Time
	if err := d.Conn(ctx).Raw(`SELECT n.runtime_state_at, s.runtime_state_at FROM nodes n
JOIN server_instance_nodes s ON s.node_id = n.id AND s.instance_id = ? WHERE n.id = ?`, inst, n1).Row().Scan(&nodeAt, &instNodeAt); err != nil {
		t.Fatal(err)
	}
	if !nodeAt.Equal(at1) || !instNodeAt.Equal(at1) {
		t.Fatalf("原样重报不该前进 runtime_state_at：%v %v", nodeAt, instNodeAt)
	}

	// 早到的旧拍：服务器心跳与原来一样按最后写入为准，实例心跳不往回拨
	early := at1.Add(-10 * time.Second)
	if res := beat(early, rows); res.Prev == nil || !res.Prev.Equal(at2) {
		t.Fatalf("旧拍应带回写之前的值：%+v", res)
	}
	sessReadHeartbeat(t, d, ctx, srv, early)
	var instAt time.Time
	if err := d.Conn(ctx).Raw(`SELECT last_heartbeat_at FROM server_instances WHERE id = ?`, inst).Row().Scan(&instAt); err != nil {
		t.Fatal(err)
	}
	if !instAt.Equal(at1) {
		t.Fatalf("实例心跳不该被旧拍往回拨：%v", instAt)
	}
}

// 真提交下并发：同一台服务器的两台机器各开几路，按不同顺序报同一批节点、指标点时刻互相撞，
// 不能死锁或报错（原来 5 条语句各自短提交，合成一条后锁持有到整拍结束，要证明不会互相卡死）。
func TestRecordBeatConcurrentInstancesPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := context.Background()
	r := New(d)
	srv := sessInsertServer(t, d, ctx)
	nodes := make([]uuid.UUID, 4)
	for i := range nodes {
		nodes[i] = sessInsertNode(t, d, ctx, srv)
	}
	insts := []uuid.UUID{srv, uuid.New()}
	for _, inst := range insts {
		if err := d.Conn(ctx).Exec(`INSERT INTO server_instances (id, server_id) VALUES (?, ?) ON CONFLICT (id) DO NOTHING`, inst, srv).Error; err != nil {
			t.Fatal(err)
		}
	}
	const workers, beats = 8, 25
	base := time.Now().UTC().Truncate(time.Second)
	statuses := []string{"running", "degraded", "down"}
	var wg sync.WaitGroup
	errc := make(chan error, workers*beats)
	for w := range workers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(w), 7))
			for i := range beats {
				order := rng.Perm(len(nodes))
				rows := make([]NodeRuntimeRow, len(order))
				for k, j := range order {
					rows[k] = NodeRuntimeRow{NodeID: nodes[j], Status: statuses[rng.IntN(len(statuses))]}
				}
				at := base.Add(time.Duration(i) * time.Second)
				_, err := r.RecordBeat(ctx, BeatWrite{
					ServerID: srv, InstanceID: insts[w%len(insts)], At: at, InstanceStaleBefore: at.Add(-45 * time.Second),
					Rows: rows, Metric: &MetricRow{RecordedAt: at, MemTotalBytes: 1},
				})
				if err != nil {
					errc <- err
				}
			}
		})
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Fatalf("并发心跳出错：%v", err)
	}
	count := func(q string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := d.Conn(ctx).Raw(q, args...).Row().Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM server_instance_nodes WHERE instance_id IN ? AND runtime_status IS NOT NULL`, insts); n != int64(len(insts)*len(nodes)) {
		t.Fatalf("每台机器每个节点一行，得 %d", n)
	}
	if n := count(`SELECT count(*) FROM node_metrics WHERE server_id = ?`, srv); n != beats {
		t.Fatalf("撞时刻的指标点应只留一个，得 %d 行", n)
	}
	if n := count(`SELECT count(*) FROM nodes WHERE server_id = ? AND runtime_status IS NOT NULL`, srv); n != int64(len(nodes)) {
		t.Fatalf("nodes 上的状态应都写了，得 %d", n)
	}
	if n := count(`SELECT count(*) FROM server_instances WHERE id IN ? AND last_heartbeat_at IS NOT NULL`, insts); n != int64(len(insts)) {
		t.Fatalf("两台机器的心跳都应写了，得 %d", n)
	}
}
