package repo

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 链式组与成员的仓储：约束翻译、编号只增、重排、端口占用、用量合并、级联删除。
func TestChainRepoPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	r := New(d)

	srvE := sessInsertServer(t, d, ctx)
	srvL := sessInsertServer(t, d, ctx)
	entry := sessInsertNode(t, d, ctx, srvE)
	entry2 := sessInsertNode(t, d, ctx, srvE)
	l1 := sessInsertNode(t, d, ctx, srvL)
	l2 := sessInsertNode(t, d, ctx, srvL)

	name := "组-" + uuid.NewString()[:8]
	g := model.ChainGroup{Name: name, EntryNodeID: entry, LinkProtocol: model.ChainLinkSS2022, Enabled: true}
	if err := r.InsertChainGroup(ctx, &g); err != nil {
		t.Fatalf("建组: %v", err)
	}
	if g.ID == uuid.Nil || g.NextCode != 1 || g.RowVersion != 1 {
		t.Fatalf("回填不对: %+v", g)
	}

	// 同入口、同名分别译成各自的哨兵（保存点隔开，免得错误弄坏事务）
	dup := func(g model.ChainGroup) error {
		if err := d.Savepoint(ctx, "sp_dup"); err != nil {
			t.Fatal(err)
		}
		err := r.InsertChainGroup(ctx, &g)
		if rerr := d.RollbackToSavepoint(ctx, "sp_dup"); rerr != nil {
			t.Fatal(rerr)
		}
		return err
	}
	if err := dup(model.ChainGroup{Name: "别名-" + uuid.NewString()[:8], EntryNodeID: entry, LinkProtocol: "ss2022", Enabled: true}); !errors.Is(err, ErrChainEntryTaken) {
		t.Fatalf("同入口应译成 ErrChainEntryTaken，得 %v", err)
	}
	if err := dup(model.ChainGroup{Name: name, EntryNodeID: entry2, LinkProtocol: "ss2022", Enabled: true}); !errors.Is(err, ErrChainNameTaken) {
		t.Fatalf("同名应译成 ErrChainNameTaken，得 %v", err)
	}
	if err := dup(model.ChainGroup{Name: "坏协议-" + uuid.NewString()[:8], EntryNodeID: entry2, LinkProtocol: "bogus", Enabled: true}); !errors.Is(err, ErrChainCheck) {
		t.Fatalf("坏协议应译成 ErrChainCheck，得 %v", err)
	}

	// 编号只增
	c1, err := r.TakeChainCode(ctx, g.ID)
	if err != nil || c1 != 1 {
		t.Fatalf("第一个编号应是 1: %d %v", c1, err)
	}
	m1 := model.ChainMember{GroupID: g.ID, Code: c1, LandingNodeID: l1, TrafficRateFactor: decimal.NewFromInt(1), Enabled: true, SortOrder: 0}
	if err := r.InsertChainMember(ctx, &m1); err != nil {
		t.Fatalf("加成员: %v", err)
	}
	c2, _ := r.TakeChainCode(ctx, g.ID)
	m2 := model.ChainMember{GroupID: g.ID, Code: c2, LandingNodeID: l2, TrafficRateFactor: decimal.RequireFromString("1.50"), Enabled: true, SortOrder: 1}
	if err := r.InsertChainMember(ctx, &m2); err != nil || c2 != 2 {
		t.Fatalf("第二个成员: code=%d err=%v", c2, err)
	}
	// 删了编号 2，下一个仍是 3，不回收
	ok, err := r.DeleteChainMember(ctx, m2.ID, m2.RowVersion)
	if err != nil || !ok {
		t.Fatalf("删成员: %v %v", ok, err)
	}
	if c3, _ := r.TakeChainCode(ctx, g.ID); c3 != 3 {
		t.Fatalf("删除后编号应继续增到 3，得 %d", c3)
	}

	// 同一落地不能入组两次
	dupM := model.ChainMember{GroupID: g.ID, Code: 9, LandingNodeID: l1, TrafficRateFactor: decimal.NewFromInt(1), Enabled: true}
	_ = d.Savepoint(ctx, "sp_m")
	if err := r.InsertChainMember(ctx, &dupM); !errors.Is(err, ErrChainLandingTaken) {
		t.Fatalf("重复落地应译成 ErrChainLandingTaken，得 %v", err)
	}
	_ = d.RollbackToSavepoint(ctx, "sp_m")

	// 重排：再加一个后整体反序
	m3 := model.ChainMember{GroupID: g.ID, Code: 3, LandingNodeID: l2, TrafficRateFactor: decimal.NewFromInt(1), Enabled: true, SortOrder: 1}
	if err := r.InsertChainMember(ctx, &m3); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReorderChainMembers(ctx, g.ID, []uuid.UUID{m3.ID, m1.ID}); err != nil {
		t.Fatal(err)
	}
	list, err := r.ChainMembersByGroup(ctx, g.ID)
	if err != nil || len(list) != 2 || list[0].ID != m3.ID || list[1].ID != m1.ID {
		t.Fatalf("重排后顺序不对: %+v err=%v", list, err)
	}
	if !list[0].TrafficRateFactor.Equal(decimal.NewFromInt(1)) {
		t.Fatalf("倍率读回不对: %s", list[0].TrafficRateFactor)
	}

	// 链路端口占用：成员链路端口算在落地所在服务器上；link_node_id 与 link_port 要成对
	linkNode := sessInsertNode(t, d, ctx, srvL)
	port := 211
	if err := r.SetChainMemberLink(ctx, m1.ID, &linkNode, &port); err != nil {
		t.Fatalf("写链路: %v", err)
	}
	ports, err := r.ServerPortsInUse(ctx, srvL)
	if err != nil {
		t.Fatal(err)
	}
	has := false
	for _, p := range ports {
		if p == 211 {
			has = true
		}
	}
	if !has {
		t.Fatalf("落地服务器的已用端口应含 211: %v", ports)
	}
	_ = d.Savepoint(ctx, "sp_l")
	if err := r.SetChainMemberLink(ctx, m1.ID, &linkNode, nil); !errors.Is(err, ErrChainCheck) {
		t.Fatalf("只有节点没端口应违反成对约束，得 %v", err)
	}
	_ = d.RollbackToSavepoint(ctx, "sp_l")

	// 入口服务器上有组
	if has, err := r.ServerHasChainGroup(ctx, srvE); err != nil || !has {
		t.Fatalf("入口服务器应报有组: %v %v", has, err)
	}
	if has, _ := r.ServerHasChainGroup(ctx, srvL); has {
		t.Fatal("落地服务器不应报有组")
	}

	// 服务器角色
	if err := r.SetServerRole(ctx, srvE, model.ServerRoleEntry); err != nil {
		t.Fatal(err)
	}
	srv, found, err := r.ServerByID(ctx, srvE, false)
	if err != nil || !found || srv.Role != model.ServerRoleEntry {
		t.Fatalf("角色读回不对: %+v %v", srv, err)
	}
	_ = d.Savepoint(ctx, "sp_r")
	if err := r.SetServerRole(ctx, srvE, "bogus"); !errors.Is(err, ErrChainCheck) {
		t.Fatalf("坏角色应违反 CHECK，得 %v", err)
	}
	_ = d.RollbackToSavepoint(ctx, "sp_r")

	// 小时用量合并
	h := time.Date(2026, 11, 18, 10, 30, 0, 0, time.UTC)
	for i := 0; i < 2; i++ {
		if err := r.AddChainMemberUsage(ctx, g.ID, 1, h.Add(time.Duration(i)*time.Minute), 100, 40); err != nil {
			t.Fatal(err)
		}
	}
	use, err := r.ChainMemberUsage(ctx, g.ID, h.Add(-time.Hour))
	if err != nil || len(use) != 1 || use[0].MemberCode != 1 || use[0].Upload != 200 || use[0].Download != 80 {
		t.Fatalf("用量合并不对: %+v err=%v", use, err)
	}

	// 删组级联删成员
	if ok, err := r.DeleteChainGroup(ctx, g.ID, g.RowVersion); err != nil || !ok {
		t.Fatalf("删组: %v %v", ok, err)
	}
	if rest, _ := r.ChainMembersByGroup(ctx, g.ID); len(rest) != 0 {
		t.Fatalf("删组后成员应级联删除: %+v", rest)
	}
}
