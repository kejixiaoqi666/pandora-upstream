package service

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// 入口链式：节点按成员编号分开报的流量按 入口倍率 × 成员倍率 扣（与订阅里显示的倍率一致）；
// 编号 0（走入口本身、老节点不分编号）只按入口倍率；编号查不到（成员已删）按 1；成员倍率按入口节点各查各的。
func TestChainMemberRateChargedPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e) // n1 倍率 1.00，n2 倍率 1.50

	addMember := func(entry uuid.UUID, code int, factor string) {
		var gid uuid.UUID
		if err := e.row(ctx, `SELECT id FROM chain_groups WHERE entry_node_id = ?`, entry).Scan(&gid); err != nil || gid == uuid.Nil {
			if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`,
				poolRandName(t, "cg"), entry).Scan(&gid); err != nil {
				t.Fatal(err)
			}
		}
		landing := seedTrafficNode(t, ctx, e, &f.server, "1.00")
		e.mustExec(t, ctx, `INSERT INTO chain_members (group_id, code, landing_node_id, traffic_rate_factor) VALUES (?, ?, ?, ?::numeric)`,
			gid, code, landing, factor)
	}
	addMember(f.n2, 3, "0.50")
	addMember(f.n1, 3, "2.00") // 同编号、不同入口：不能串

	r := TrafficReport{ReportID: "cr-1", Entries: []TrafficEntry{
		{NodeID: f.n2, UID: f.uidA, Upload: 60, Download: 40},               // 100 × 1.5 = 150
		{NodeID: f.n2, UID: f.uidA, ChainCode: 3, Upload: 100},              // 100 × 1.5 × 0.5 = 75
		{NodeID: f.n2, UID: f.uidA, ChainCode: 9, Download: 10},             // 编号查不到：10 × 1.5 = 15
		{NodeID: f.n1, UID: f.uidB, ChainCode: 3, Upload: 50, Download: 50}, // 100 × 1.0 × 2.0 = 200
	}}
	if err := e.svc.IngestTraffic(ctx, f.server, r, f.members); err != nil {
		t.Fatalf("IngestTraffic: %v", err)
	}
	if got := userHourBilled(t, ctx, e, f.n2, f.subA, e.hour); got != 240 {
		t.Fatalf("(n2, A) 计费 %d，应为 150 + 75 + 15 = 240", got)
	}
	if got := userHourBilled(t, ctx, e, f.n1, f.subB, e.hour); got != 200 {
		t.Fatalf("(n1, B) 计费 %d，应为 100 × 1.0 × 2.0 = 200", got)
	}
	if _, _, billed := nodeHour(t, ctx, e, f.n2, e.hour); billed != 240 {
		t.Fatalf("n2 节点计费 %d，应为 240", billed)
	}
	// 节点本周期用量是实际字节，不乘倍率
	var used int64
	if err := e.row(ctx, `SELECT traffic_used_bytes FROM nodes WHERE id = ?`, f.n2).Scan(&used); err != nil || used != 210 {
		t.Fatalf("n2 实际用量 %d（%v），应为 210", used, err)
	}
	// 留档带编号；同一份重放不重复扣
	var archived string
	if err := e.row(ctx, `SELECT entries::text FROM node_traffic_reports WHERE server_id = ? AND report_id = 'cr-1'`, f.server).Scan(&archived); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(archived, `"chain_code": 3`) || !strings.Contains(archived, `"chain_code": 9`) {
		t.Fatalf("留档应带成员编号：%s", archived)
	}
	calls := e.charger.callCount()
	if err := e.svc.IngestTraffic(ctx, f.server, r, f.members); err != nil {
		t.Fatalf("重放: %v", err)
	}
	if e.charger.callCount() != calls || userHourBilled(t, ctx, e, f.n2, f.subA, e.hour) != 240 {
		t.Fatal("同一份重放不该再扣")
	}
	// 同编号换了成员编号是不同内容：冲突，不入账
	r.Entries[1].ChainCode = 4
	if err := e.svc.IngestTraffic(ctx, f.server, r, f.members); err == nil {
		t.Fatal("同一编号、成员编号不同应报冲突")
	}
}
