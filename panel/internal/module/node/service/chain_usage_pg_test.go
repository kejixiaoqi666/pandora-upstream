package service

import (
	"testing"

	"github.com/google/uuid"
)

// 链路节点上服务账号（uid -1）的字节记进所属成员的小时汇总；入口节点的真实用户照旧扣量，成员汇总不影响它；
// 同一小时两份上报合并；不是链路节点的 uid ≤ 0 条目不记。
func TestChainMemberUsageFromLinkNodePG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)

	var gid uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`,
		poolRandName(t, "cg"), f.n1).Scan(&gid); err != nil {
		t.Fatal(err)
	}
	link := seedTrafficNode(t, ctx, e, &f.server, "1.00")
	landing := seedTrafficNode(t, ctx, e, &f.server, "1.00")
	e.mustExec(t, ctx, `INSERT INTO chain_members (group_id, code, landing_node_id, link_node_id, link_port) VALUES (?, 3, ?, ?, 211)`,
		gid, landing, link)

	r1 := TrafficReport{ReportID: "cm-1", Entries: []TrafficEntry{
		{NodeID: f.n1, UID: f.uidA, Upload: 100, Download: 200},
		{NodeID: link, UID: -1, Upload: 7, Download: 90},
		{NodeID: f.n2, UID: 0, Upload: 1, Download: 1}, // 不是链路节点：不记
	}}
	if err := e.svc.IngestTraffic(ctx, f.server, r1, f.members); err != nil {
		t.Fatalf("r1: %v", err)
	}
	r2 := TrafficReport{ReportID: "cm-2", Entries: []TrafficEntry{
		{NodeID: link, UID: -1, Upload: 3, Download: 10},
	}}
	if err := e.svc.IngestTraffic(ctx, f.server, r2, f.members); err != nil {
		t.Fatalf("r2: %v", err)
	}
	// 同编号重放不重复记
	if err := e.svc.IngestTraffic(ctx, f.server, r2, f.members); err != nil {
		t.Fatalf("r2 重放: %v", err)
	}

	var rows int
	var up, down int64
	if err := e.row(ctx, `SELECT count(*), coalesce(sum(upload), 0), coalesce(sum(download), 0)
		FROM chain_member_usage_hourly WHERE group_id = ? AND member_code = 3`, gid).Scan(&rows, &up, &down); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || up != 10 || down != 100 {
		t.Fatalf("成员汇总 rows=%d up=%d down=%d，应为 1 行 10/100", rows, up, down)
	}
	var other int
	if err := e.row(ctx, `SELECT count(*) FROM chain_member_usage_hourly WHERE group_id = ?`, gid).Scan(&other); err != nil || other != 1 {
		t.Fatalf("不该为别的编号写行：%d %v", other, err)
	}
	// 另一台服务器上的链路节点：这台服务器替它报的字节不记进那个成员
	var otherServer uuid.UUID
	if err := e.row(ctx, `INSERT INTO servers (name, status) VALUES (?, 'draft') RETURNING id`, poolRandName(t, "srv")).Scan(&otherServer); err != nil {
		t.Fatal(err)
	}
	foreignLink := seedTrafficNode(t, ctx, e, &otherServer, "1.00")
	foreignLanding := seedTrafficNode(t, ctx, e, &otherServer, "1.00")
	e.mustExec(t, ctx, `INSERT INTO chain_members (group_id, code, landing_node_id, link_node_id, link_port) VALUES (?, 4, ?, ?, 212)`,
		gid, foreignLanding, foreignLink)
	r3 := TrafficReport{ReportID: "cm-3", Entries: []TrafficEntry{
		{NodeID: foreignLink, UID: -1, Upload: 500, Download: 500},
	}}
	if err := e.svc.IngestTraffic(ctx, f.server, r3, f.members); err != nil {
		t.Fatalf("r3: %v", err)
	}
	if err := e.row(ctx, `SELECT count(*) FROM chain_member_usage_hourly WHERE group_id = ? AND member_code = 4`, gid).Scan(&other); err != nil || other != 0 {
		t.Fatalf("替别的服务器的链路节点报的用量不该记：%d %v", other, err)
	}
	// 入口节点的真实用户用量不受影响：n1 只有 100+200
	var used int64
	if err := e.row(ctx, `SELECT traffic_used_bytes FROM nodes WHERE id = ?`, f.n1).Scan(&used); err != nil || used != 300 {
		t.Fatalf("入口节点用量 %d（%v），应为 300", used, err)
	}
}
