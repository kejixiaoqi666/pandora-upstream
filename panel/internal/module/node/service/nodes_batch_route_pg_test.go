package service

// 批量修改里加入 / 移出路由组（2026-12-01）。

import (
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestBatchEditNodeRouteGroupsPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	srv := e.readyServer(t, ctx, "batch-rg-srv")
	n1 := e.ssNode(t, ctx, srv.ID, "n1", 22101)
	n2 := e.ssNode(t, ctx, srv.ID, "n2", 22102)
	ga, err := e.svc.CreateRouteGroup(ctx, RouteGroupCreate{Name: e.name("A")})
	if err != nil {
		t.Fatal(err)
	}
	gb, err := e.svc.CreateRouteGroup(ctx, RouteGroupCreate{Name: e.name("B")})
	if err != nil {
		t.Fatal(err)
	}
	// n1 原来就在 B
	if _, err := e.svc.SetNodeRouteGroups(ctx, n1.ID, n1.RowVersion, []uuid.UUID{gb.ID}); err != nil {
		t.Fatal(err)
	}
	groupsOf := func(id uuid.UUID) []uuid.UUID {
		t.Helper()
		rows, err := e.svc.repo.NodeRouteGroups(ctx, []uuid.UUID{id})
		if err != nil {
			t.Fatal(err)
		}
		var out []uuid.UUID
		for _, r := range rows {
			out = append(out, r.GroupID)
		}
		return normalizeIDs(out)
	}
	refs := func() []NodeVersionRef {
		t.Helper()
		var out []NodeVersionRef
		for _, id := range []uuid.UUID{n1.ID, n2.ID} {
			n, err := e.svc.GetAdminNode(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, NodeVersionRef{ID: id, RowVersion: n.RowVersion})
		}
		return out
	}

	// 加入 A：两个都进 A，n1 原有的 B 不动
	if _, err := e.svc.BatchEditNodes(ctx, NodeBatchEdit{Items: refs(), Set: NodeBatchFields{RouteGroupsAdd: []uuid.UUID{ga.ID}}}); err != nil {
		t.Fatal(err)
	}
	if got, want := groupsOf(n1.ID), normalizeIDs([]uuid.UUID{ga.ID, gb.ID}); !slices.Equal(got, want) {
		t.Fatalf("n1 应在 A、B：%v", got)
	}
	if got := groupsOf(n2.ID); !slices.Equal(got, []uuid.UUID{ga.ID}) {
		t.Fatalf("n2 应只在 A：%v", got)
	}

	// 移出 B：n1 只剩 A，n2 不受影响
	if _, err := e.svc.BatchEditNodes(ctx, NodeBatchEdit{Items: refs(), Set: NodeBatchFields{RouteGroupsRemove: []uuid.UUID{gb.ID}}}); err != nil {
		t.Fatal(err)
	}
	if got := groupsOf(n1.ID); !slices.Equal(got, []uuid.UUID{ga.ID}) {
		t.Fatalf("n1 移出 B 后应只在 A：%v", got)
	}

	// 同一个组既加又移：422
	if _, err := e.svc.BatchEditNodes(ctx, NodeBatchEdit{Items: refs(), Set: NodeBatchFields{RouteGroupsAdd: []uuid.UUID{gb.ID}, RouteGroupsRemove: []uuid.UUID{gb.ID}}}); !isValidation(err) {
		t.Fatalf("既加又移应 422：%v", err)
	}

	// 不存在的组：422（错误带出是哪个节点）
	if _, err := e.svc.BatchEditNodes(ctx, NodeBatchEdit{Items: refs(), Set: NodeBatchFields{RouteGroupsAdd: []uuid.UUID{uuid.New()}}}); !isValidation(err) {
		t.Fatalf("不存在的组应 422：%v", err)
	}
}
