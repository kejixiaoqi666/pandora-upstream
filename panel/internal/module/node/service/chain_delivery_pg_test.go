package service

import (
	"testing"
	"time"
)

// 入口节点有链式组时，订阅只出成员线路（按组内顺序、成员名空则用落地节点名）；
// 停用成员、停用组都有对应效果；组全空时入口节点照出自己的线。
func TestDeliverableNodesChainPG(t *testing.T) {
	e, ctx := newDeliveryEnv(t)

	g := e.dGroup(t, ctx)
	p := e.dPool(t, ctx, PoolActive, g)
	srv := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	entry := e.dNode(t, ctx, &p, srv, "active", 25000, "入口节点")
	srv2 := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	l1 := e.dNode(t, ctx, nil, srv2, "active", 25001, "落地甲")
	srv3 := e.dServer(t, ctx, "ready", ptrDur(time.Minute))
	l2 := e.dNode(t, ctx, nil, srv3, "active", 25002, "落地乙")
	v := e.dVersion(t, ctx, nil, nil, p)

	gid := e.insertID(t, ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES ('测试组', ?) RETURNING id`, entry)
	e.mustExec(t, ctx, `INSERT INTO chain_members (group_id, code, landing_node_id, name, traffic_rate_factor, sort_order)
		VALUES (?, 1, ?, NULL, 1.00, 2), (?, 2, ?, '自定义乙', 1.50, 1)`, gid, l1, gid, l2)

	type line struct {
		name string
		code int
	}
	lines := func() []line {
		t.Helper()
		nodes, err := e.svc.loadDeliverableNodes(ctx, v, &g)
		if err != nil {
			t.Fatalf("loadDeliverableNodes 失败: %v", err)
		}
		var out []line
		for _, n := range nodes {
			out = append(out, line{n.Name, n.ChainCode})
		}
		return out
	}
	// 池里只有入口节点：两个成员线路，乙排在前（sort_order 1），入口自己的线不出
	got := lines()
	if len(got) != 2 || got[0] != (line{"自定义乙", 2}) || got[1] != (line{"落地甲", 1}) {
		t.Fatalf("应只出两条成员线路（乙在前），实际 %+v", got)
	}

	// 外部落地成员（没有落地节点）：也出一条线路，名字用成员名
	e.mustExec(t, ctx, `INSERT INTO chain_members (group_id, code, name, external_outbound, sort_order)
		VALUES (?, 3, '外部丙', '{"type":"socks","settings":{"server":"x.example","server_port":1080}}', 3)`, gid)
	if got := lines(); len(got) != 3 || got[2] != (line{"外部丙", 3}) {
		t.Fatalf("外部成员应排在最后出一条线路，实际 %+v", got)
	}
	e.mustExec(t, ctx, `DELETE FROM chain_members WHERE group_id = ? AND code = 3`, gid)

	// 停用一个成员
	e.mustExec(t, ctx, `UPDATE chain_members SET enabled = false WHERE group_id = ? AND code = 2`, gid)
	if got := lines(); len(got) != 1 || got[0].code != 1 {
		t.Fatalf("停用乙后应只剩甲，实际 %+v", got)
	}

	// 停用整组：入口节点照出自己的线
	e.mustExec(t, ctx, `UPDATE chain_groups SET enabled = false WHERE id = ?`, gid)
	if got := lines(); len(got) != 1 || got[0].name != "入口节点" || got[0].code != 0 {
		t.Fatalf("停用组后应出入口自己的线，实际 %+v", got)
	}
}
