package repo

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 退役节点不再有运行状态（迁移 00144，11-12 体检 21 个退役节点仍显示「运行中」）：
//   - 退役那一刻清空运行状态；
//   - 之后心跳再报这个节点也不写回（旧节点端、竞态）；
//   - 库里 nodes_retired_runtime_shape 兜底，直接写也拒。
func TestRetiredNodeHasNoRuntimePG(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	r := New(d)
	srv := sessInsertServer(t, d, ctx)
	n := sessInsertNode(t, d, ctx, srv)
	at := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	beat := func(at time.Time) BeatResult {
		t.Helper()
		res, err := r.RecordBeat(ctx, BeatWrite{ServerID: srv, At: at, Rows: []NodeRuntimeRow{{NodeID: n, Status: "running"}}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := beat(at); len(res.Changed) != 1 {
		t.Fatalf("在役前的心跳应写运行状态：%+v", res)
	}
	runtime := func() *string {
		t.Helper()
		var s *string
		if err := d.Conn(ctx).Raw(`SELECT runtime_status FROM nodes WHERE id = ?`, n).Row().Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := runtime(); s == nil || *s != "running" {
		t.Fatalf("前置：应是 running，实际 %v", s)
	}

	var ver int64
	if err := d.Conn(ctx).Raw(`SELECT row_version FROM nodes WHERE id = ?`, n).Row().Scan(&ver); err != nil {
		t.Fatal(err)
	}
	ok, err := r.SetNodeServing(ctx, n, "draft", ver, "retired")
	if err != nil || !ok {
		t.Fatalf("退役：ok=%v err=%v", ok, err)
	}
	if s := runtime(); s != nil {
		t.Fatalf("退役后运行状态应为空，实际 %q", *s)
	}

	if res := beat(at.Add(10 * time.Second)); len(res.Changed) != 0 {
		t.Fatalf("退役节点的心跳不应算变化：%+v", res)
	}
	if s := runtime(); s != nil {
		t.Fatalf("心跳把退役节点的运行状态写回了：%q", *s)
	}

	err = d.Conn(ctx).Exec(`UPDATE nodes SET runtime_status = 'running', runtime_state_at = now() WHERE id = ?`, n).Error
	if err == nil {
		t.Fatal("库里应拒绝给退役节点写运行状态")
	}
}
