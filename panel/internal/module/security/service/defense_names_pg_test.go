package service

// 防御表补服务器名（defense_names.go）的 PostgreSQL 集成测试：名字经节点侧端口读 node 的表，排序在本模块做。

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
)

// 按服务器名排序（库的 C 排序，区分大小写），同名按 id 字节序；
// 不在役（草稿、已退役、已删除）与服务器表里没有的行去掉：没在服务的机器还在上报时不该出现在「要看」里。
func TestWithServerNamesOrderAndDropPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	suffix := poolRandName(t, "")
	server := func(name string) uuid.UUID {
		t.Helper()
		id := seedTrafficServer(t, ctx, e)
		e.mustExec(t, ctx, `UPDATE servers SET name = ? WHERE id = ?`, name, id)
		return id
	}
	b, upper, a := server("dsv-b-"+suffix), server("dsv-B-"+suffix), server("dsv-a-"+suffix)
	draining, maint := server("dsv-c-"+suffix), server("dsv-d-"+suffix)
	e.mustExec(t, ctx, `UPDATE servers SET status = 'draining' WHERE id = ?`, draining)
	e.mustExec(t, ctx, `UPDATE servers SET status = 'maintenance' WHERE id = ?`, maint)
	draft := server("dsv-draft-" + suffix)
	e.mustExec(t, ctx, `UPDATE servers SET status = 'draft' WHERE id = ?`, draft)
	retired := server("dsv-retired-" + suffix)
	e.mustExec(t, ctx, `UPDATE servers SET status = 'retired', retired_at = now() WHERE id = ?`, retired)
	deleted := server("dsv-deleted-" + suffix)
	e.mustExec(t, ctx, `UPDATE servers SET status = 'retired', retired_at = now(), deleted_at = now() WHERE id = ?`, deleted)
	missing := uuid.New()
	var rows []repo.DefenseServerRow
	for _, id := range []uuid.UUID{maint, b, missing, draft, a, retired, deleted, draining, upper} {
		rows = append(rows, repo.DefenseServerRow{ServerID: id})
	}
	out, err := e.svc.withServerNames(ctx, rows)
	if err != nil {
		t.Fatal(err)
	}
	var got []uuid.UUID
	for _, r := range out {
		if r.ServerName == "" {
			t.Fatalf("留下的行都应有名字：%+v", r)
		}
		got = append(got, r.ServerID)
	}
	if want := []uuid.UUID{upper, a, b, draining, maint}; !slices.Equal(got, want) {
		t.Fatalf("应按 B、a、b、c、d 排，并去掉草稿、已退役、已删除与不存在的服务器：得 %v，期望 %v", got, want)
	}
}
