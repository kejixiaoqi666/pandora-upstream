package service

// 独立节点授权单独计流量（00183）之后，流量入账要锁授权行：与删节点（节点行 → 收回授权）的锁序。

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	usagerepo "github.com/aegispanel/aegis/internal/module/usage/repo"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// allMembers 把任何 (节点, uid) 都当作在名单里。
type allMembers struct{}

func (allMembers) Has(uuid.UUID, int64) bool { return true }

// waitLockWaiters 等到本库至少有 n 个会话卡在锁上。
func waitLockWaiters(t *testing.T, e *env, ctx context.Context, n int64) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if e.count(t, ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) >= n {
			return
		}
	}
	t.Fatalf("没等到 %d 个卡在锁上的会话", n)
}

// TestIngestVsDeleteNodeGrantLockOrderPG：流量入账已锁住授权行、卡在套餐配额上时，管理员删这个节点（锁节点行 → 收回授权）。
// 入账先按 id 锁本份上报的节点行（ServerNodeRateRules），删节点在节点行上等它提交，两边都成功、不死锁；
// 授权记上这份流量后才被收回，套餐只扣没有授权的那个节点上的部分；退款仍按预检的合计（与流量无关）。
// 改前入账到最后 AddNodeUsage 才锁节点行，与删节点反序：删节点先等授权、入账再等节点行，删节点成为死锁牺牲方回 40P01。
func TestIngestVsDeleteNodeGrantLockOrderPG(t *testing.T) {
	e, ctx, ns, f := raceEnv(t)
	ns.UseUsage(usagesvc.New(usagerepo.New(testkit.DB(t)), e.subs, nil))
	u := e.mkUser(t, ctx)
	sub := e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	e.buyNode(t, ctx, u, f.month, "gt-race")
	var server uuid.UUID
	if err := e.row(ctx, `SELECT server_id FROM nodes WHERE id = ?`, f.node).Scan(&server); err != nil {
		t.Fatal(err)
	}
	// 同一台服务器上另一个节点（没有授权）：这份上报落在它上面的部分扣套餐，入账锁完授权后要去锁配额行
	var plain uuid.UUID
	if err := e.row(ctx, `INSERT INTO nodes (name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4,
		protocol_schema_version, protocol_config) VALUES (?, '普通线路', ?, 'active', 'vless', 'node.example.test', 24002, 'tcp', 1, '{}'::jsonb) RETURNING id`,
		"plain-"+randHex(6), server).Scan(&plain); err != nil {
		t.Fatal(err)
	}
	prev, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	rv := e.count(t, ctx, `SELECT row_version FROM nodes WHERE id = ?`, f.node)

	// 锁住这份订阅的配额行：入账锁完节点（改后）与授权之后卡在这里
	hold := testkit.DB(t).Conn(context.Background()).Begin()
	t.Cleanup(func() { hold.Rollback() }) // 中途失败也放开，免得清表卡住
	if err := hold.Exec(`SELECT id FROM quota_balances WHERE subscription_id = ? FOR UPDATE`, sub.ID).Error; err != nil {
		t.Fatal(err)
	}
	ingested := make(chan error, 1)
	go func() {
		ingested <- ns.IngestTraffic(ctx, server, nodesvc.TrafficReport{ReportID: "gt-race-1", Entries: []nodesvc.TrafficEntry{
			{NodeID: f.node, UID: sub.NodeUID, Upload: 1200, Download: 3400},
			{NodeID: plain, UID: sub.NodeUID, Upload: 70, Download: 700},
		}}, allMembers{})
	}()
	select {
	case err := <-ingested:
		t.Fatalf("入账应卡在配额行上，却先结束了：%v", err)
	case <-time.After(300 * time.Millisecond):
	}
	waitLockedOn(t, e, ctx, "quota_balances")
	deleted := make(chan error, 1)
	go func() { deleted <- ns.DeleteNode(asAdmin(ctx, uuid.New()), f.node, rv, "", prev.RefundTotal) }()
	waitLockWaiters(t, e, ctx, 2)
	hold.Rollback()

	ierr, derr := within(t, ingested, "入账"), within(t, deleted, "删节点")
	if deadlocked(ierr) || deadlocked(derr) {
		t.Fatalf("入账与删节点死锁：入账 %v；删节点 %v", ierr, derr)
	}
	if ierr != nil || derr != nil {
		t.Fatalf("入账 %v；删节点 %v", ierr, derr)
	}
	if n := e.count(t, ctx, `SELECT traffic_used FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'revoked'`, f.node, u); n != 4600 {
		t.Fatalf("收回前应记上这份流量 4600，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT consumed FROM quota_balances WHERE subscription_id = ? AND metric = 'traffic.bytes'`, sub.ID); n != 770 {
		t.Fatalf("套餐配额只扣普通线路的 770，得 %d", n)
	}
}
