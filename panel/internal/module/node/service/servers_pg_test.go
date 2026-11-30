package service

// 服务器后台编排的 PG 集成测试。

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestServerCreateGetListCounts(t *testing.T) {
	e, ctx := newInvEnv(t)
	created, err := e.svc.CreateServer(ctx, ServerInput{Name: e.name("srv-list"), PublicIPv4: "203.0.113.11"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Status != ServerDraft || created.CapacityNodes != 32 {
		t.Fatalf("新建应为 draft、容量 32：%+v", created)
	}
	got, err := e.svc.GetServer(ctx, created.ID)
	if err != nil || got.Name != created.Name {
		t.Fatalf("GetServer: %v %+v", err, got)
	}
	srv := e.server(t, ctx, "srv-nodes")
	_ = e.ssNode(t, ctx, srv.ID, "n1", 21001)
	gotSrv, _ := e.svc.GetServer(ctx, srv.ID)
	if gotSrv.NodeCount != 1 || gotSrv.ActiveNodeCount != 0 {
		t.Fatalf("计数应为 1/0：%+v", gotSrv)
	}
	all, err := e.svc.ListServers(ctx, ServerFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if !invServerListed(all, created.ID) {
		t.Fatal("列表应含新建服务器")
	}
	byStatus, err := e.svc.ListServers(ctx, ServerFilter{Status: ServerDraft})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range byStatus {
		if s.Status != ServerDraft {
			t.Fatalf("按 draft 筛出非 draft：%+v", s)
		}
	}
	byQ, err := e.svc.ListServers(ctx, ServerFilter{Query: "srv-list"})
	if err != nil {
		t.Fatal(err)
	}
	if !invServerListed(byQ, created.ID) {
		t.Fatalf("按 q 应命中 %q", created.Name)
	}
}

func invServerListed(list []Server, id uuid.UUID) bool {
	for _, s := range list {
		if s.ID == id {
			return true
		}
	}
	return false
}

func TestServerPatchVersionCapacityNameRegion(t *testing.T) {
	e, ctx := newInvEnv(t)
	s := e.server(t, ctx, "patch-a")
	region := "Malaysia Kuala Lumpur"
	got, err := e.svc.PatchServer(ctx, s.ID, ServerPatch{RowVersion: s.RowVersion, Region: &region})
	if err != nil {
		t.Fatal(err)
	}
	if got.RegionCode == nil || *got.RegionCode != "MY" || got.City != "Kuala Lumpur" {
		t.Fatalf("地区应规整成 MY / Kuala Lumpur：%v %q", got.RegionCode, got.City)
	}
	_, err = e.svc.PatchServer(ctx, s.ID, ServerPatch{RowVersion: s.RowVersion, Name: &region})
	ee := invWantCode(t, err, errs.Conflict)
	if !strings.HasPrefix(ee.Fields["row_version"], "current=") {
		t.Fatalf("版本冲突字段：%v", ee.Fields)
	}
	s2 := e.server(t, ctx, "patch-b")
	_ = e.ssNode(t, ctx, s2.ID, "occ", 21002)
	_ = e.ssNode(t, ctx, s2.ID, "occ2", 21003)
	one := 1
	_, err = e.svc.PatchServer(ctx, s2.ID, ServerPatch{RowVersion: s2.RowVersion, CapacityNodes: &one})
	ee = invWantCode(t, err, errs.Conflict)
	if ee.Fields["capacity_nodes"] != "minimum=2" {
		t.Fatalf("容量下限：%v", ee.Fields)
	}
	dup := s.Name
	err = e.invSavepoint(t, ctx, func() error {
		_, err := e.svc.PatchServer(ctx, s2.ID, ServerPatch{RowVersion: s2.RowVersion, Name: &dup})
		return err
	})
	ee = invWantCode(t, err, errs.Conflict)
	if ee.Fields["name"] == "" {
		t.Fatalf("重名应标 name：%v", ee.Fields)
	}
	empty := ""
	got, err = e.svc.PatchServer(ctx, s.ID, ServerPatch{RowVersion: s.RowVersion + 1, Region: &empty})
	if err != nil {
		t.Fatal(err)
	}
	if got.RegionCode != nil || got.City != "" {
		t.Fatalf("空串应清空地区：%v %q", got.RegionCode, got.City)
	}
}

// 地区的写入口径：认不出的文本标在 region 上；给了 region_code / city 以它们为准；只给城市时沿用原来的代码；
// 清掉代码时城市一起清；有城市没代码标在 city 上。
func TestServerRegionWrites(t *testing.T) {
	e, ctx := newInvEnv(t)
	str := func(v string) *string { return &v }
	_, err := e.svc.CreateServer(ctx, ServerInput{Name: e.name("rg-bad"), Region: "火星 基地"})
	if ee := invWantCode(t, err, errs.ValidationFailed); ee.Fields["region"] == "" {
		t.Fatalf("认不出应标 region：%v", ee.Fields)
	}
	s, err := e.svc.CreateServer(ctx, ServerInput{Name: e.name("rg-a"), Region: "忽略我", RegionCode: str("jp"), City: str(" 大阪 ")})
	if err != nil {
		t.Fatal(err)
	}
	if s.RegionCode == nil || *s.RegionCode != "JP" || s.City != "大阪" {
		t.Fatalf("显式代码与城市优先：%v %q", s.RegionCode, s.City)
	}
	s, err = e.svc.PatchServer(ctx, s.ID, ServerPatch{RowVersion: s.RowVersion, City: str("东京")})
	if err != nil {
		t.Fatal(err)
	}
	if s.RegionCode == nil || *s.RegionCode != "JP" || s.City != "东京" {
		t.Fatalf("只给城市应沿用代码：%v %q", s.RegionCode, s.City)
	}
	_, err = e.svc.PatchServer(ctx, s.ID, ServerPatch{RowVersion: s.RowVersion, RegionCode: str("XX")})
	if ee := invWantCode(t, err, errs.ValidationFailed); ee.Fields["region_code"] == "" {
		t.Fatalf("非正式代码应标 region_code：%v", ee.Fields)
	}
	_, err = e.svc.PatchServer(ctx, s.ID, ServerPatch{RowVersion: s.RowVersion, RegionCode: str(""), City: str("东京")})
	if ee := invWantCode(t, err, errs.ValidationFailed); ee.Fields["city"] == "" {
		t.Fatalf("有城市没代码应标 city：%v", ee.Fields)
	}
	s, err = e.svc.PatchServer(ctx, s.ID, ServerPatch{RowVersion: s.RowVersion, RegionCode: str("")})
	if err != nil {
		t.Fatal(err)
	}
	if s.RegionCode != nil || s.City != "" {
		t.Fatalf("清代码应连城市一起清：%v %q", s.RegionCode, s.City)
	}
}

func TestServerStatusIllegalAndReadyRequiresActive(t *testing.T) {
	e, ctx := newInvEnv(t)
	s := e.server(t, ctx, "st-ill")
	_, err := e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerReady, "")
	ee := invWantCode(t, err, errs.Conflict)
	if ee.Fields["nodes"] != "requires_valid_active_node" {
		t.Fatalf("无在役节点进 ready：%v", ee.Fields)
	}
	s = e.readyServer(t, ctx, "st-ready-ret")
	_, err = e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerRetired, "")
	_ = invWantCode(t, err, errs.Conflict)
	s = e.server(t, ctx, "st-draft-drain")
	_, err = e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerDraining, "")
	_ = invWantCode(t, err, errs.Conflict)
}

func TestServerStatusLegalPathToRetired(t *testing.T) {
	e, ctx := newInvEnv(t)
	s := e.server(t, ctx, "st-path")
	e.enroll(t, ctx, s.ID)
	n := e.ssNode(t, ctx, s.ID, "st-node", 21003)
	s, err := e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerMaintenance, "m")
	if err != nil {
		t.Fatal(err)
	}
	s, err = e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerDraining, "d")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ActivateNode(ctx, n.ID, n.RowVersion); err != nil {
		t.Fatal(err)
	}
	s, _ = e.svc.GetServer(ctx, s.ID)
	if s.Status != ServerReady {
		t.Fatalf("上线后服务器应为 ready，实际 %s", s.Status)
	}
	s, err = e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerDraining, "again")
	if err != nil {
		t.Fatal(err)
	}
	s, err = e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerRetired, "done")
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != ServerRetired {
		t.Fatalf("应为 retired：%+v", s)
	}
}

func TestServerStatusRetiredNoChange(t *testing.T) {
	e, ctx := newInvEnv(t)
	s := e.server(t, ctx, "st-ret")
	_, err := e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerRetired, "")
	if err != nil {
		t.Fatal(err)
	}
	s, _ = e.svc.GetServer(ctx, s.ID)
	_, err = e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerMaintenance, "")
	_ = invWantCode(t, err, errs.Conflict)
}

// 照 Xboard 一键删除（用户 2026-11-28 定）：在役服务器也能直接删，在役节点随之退役；版本过期仍 409。
func TestServerDeleteReadyAndDraft(t *testing.T) {
	e, ctx := newInvEnv(t)
	ready, live := invActiveNode(t, e, ctx, "del-ready", "del-live", 21012)
	ready, _ = e.svc.GetServer(ctx, ready.ID)
	err := e.svc.DeleteServer(ctx, ready.ID, ready.RowVersion+1)
	_ = invWantCode(t, err, errs.Conflict)
	if err := e.svc.DeleteServer(ctx, ready.ID, ready.RowVersion); err != nil {
		t.Fatalf("在役服务器应能直接删：%v", err)
	}
	if _, err := e.svc.GetServer(ctx, ready.ID); err == nil {
		t.Fatal("删掉的服务器不应再取到")
	}
	if st, _ := invServingOf(t, e, ctx, live.ID); st != NodeRetired {
		t.Fatalf("在役节点应随服务器退役：%s", st)
	}
	draft := e.server(t, ctx, "del-draft")
	id := draft.ID
	if err := e.svc.DeleteServer(ctx, id, draft.RowVersion); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.GetServer(ctx, id)
	_ = invWantCode(t, err, errs.NotFound)
	list, _ := e.svc.ListServers(ctx, ServerFilter{Query: draft.Name})
	if invServerListed(list, id) {
		t.Fatal("列表不应再含已删服务器")
	}
}

// 删服务器：在役节点退役；草稿与已停用的只解绑、留作配置（用户 2026-10-20 定），端口值留着、能再绑到别的服务器。
func TestServerDeleteRetiredDetachesNodes(t *testing.T) {
	e, ctx := newInvEnv(t)
	s := e.server(t, ctx, "del-cascade")
	e.enroll(t, ctx, s.ID)
	n := e.ssNode(t, ctx, s.ID, "live", 21004)
	if _, err := e.svc.ActivateNode(ctx, n.ID, n.RowVersion); err != nil {
		t.Fatal(err)
	}
	draft := e.ssNode(t, ctx, s.ID, "keep-draft", 21007)
	off := e.ssNode(t, ctx, s.ID, "keep-off", 21008)
	if _, err := e.svc.ActivateNode(ctx, off.ID, off.RowVersion); err != nil {
		t.Fatal(err)
	}
	_, v := invServingOf(t, e, ctx, off.ID)
	if err := e.svc.BatchNodeStatus(ctx, NodeStatusBatch{ServingStatus: NodeDisabled, Reason: "删机前停用",
		Items: []NodeVersionRef{{ID: off.ID, RowVersion: v}}}); err != nil {
		t.Fatal(err)
	}
	n, _ = e.svc.GetAdminNode(ctx, n.ID)
	if err := e.exec(ctx, `UPDATE servers SET status = 'retired', retired_at = now() WHERE id = ?`, s.ID); err != nil {
		t.Fatal(err)
	}
	s, _ = e.svc.GetServer(ctx, s.ID)
	var rvBefore int64
	if err := e.row(ctx, `SELECT row_version FROM nodes WHERE id = ?`, n.ID).Scan(&rvBefore); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.DeleteServer(ctx, s.ID, s.RowVersion); err != nil {
		t.Fatal(err)
	}
	var status string
	var serverID *uuid.UUID
	var retiredAt *string
	var rvAfter int64
	if err := e.row(ctx, `SELECT serving_status, server_id, retired_at::text, row_version FROM nodes WHERE id = ?`, n.ID).
		Scan(&status, &serverID, &retiredAt, &rvAfter); err != nil {
		t.Fatal(err)
	}
	if status != NodeRetired || serverID != nil || retiredAt == nil || rvAfter <= rvBefore {
		t.Fatalf("在役节点应退役、摘机、版本增：status=%s server=%v retired=%v rv %d→%d",
			status, serverID, retiredAt, rvBefore, rvAfter)
	}

	other := e.server(t, ctx, "del-cascade-b")
	for _, c := range []struct {
		id     uuid.UUID
		status string
		port   int
	}{{draft.ID, NodeDraft, 21007}, {off.ID, NodeDisabled, 21008}} {
		got, err := e.svc.GetAdminNode(ctx, c.id)
		if err != nil {
			t.Fatal(err)
		}
		if got.ServingStatus != c.status || got.ServerID != nil || got.ServerPort == nil || *got.ServerPort != c.port {
			t.Fatalf("%s 节点应只解绑、状态与端口不变：%+v", c.status, got)
		}
		if _, err := e.svc.BindNode(ctx, c.id, NodeBindInput{RowVersion: got.RowVersion, ServerID: other.ID}); err != nil {
			t.Fatalf("解绑留下的 %s 节点应能再绑：%v", c.status, err)
		}
	}
}

func TestServerSetStatusBumpsEpochsCommitted(t *testing.T) {
	e, ctx := newInvEnvCommitted(t)
	s := e.server(t, ctx, "epoch-srv")
	e.enroll(t, ctx, s.ID)
	n := e.ssNode(t, ctx, s.ID, "epoch-n", 21007)
	if _, err := e.svc.ActivateNode(ctx, n.ID, n.RowVersion); err != nil {
		t.Fatal(err)
	}
	s, _ = e.svc.GetServer(ctx, s.ID)
	u0, c0 := e.epoch(t, UsersEpochKey), e.epoch(t, ConfigEpochKey)
	_, err := e.svc.SetServerStatus(ctx, s.ID, s.RowVersion, ServerMaintenance, "notify")
	if err != nil {
		t.Fatal(err)
	}
	if e.epoch(t, UsersEpochKey) != u0+1 || e.epoch(t, ConfigEpochKey) != c0+1 {
		t.Fatalf("改状态应各推进 1：users %d→%d config %d→%d",
			u0, e.epoch(t, UsersEpochKey), c0, e.epoch(t, ConfigEpochKey))
	}
}
