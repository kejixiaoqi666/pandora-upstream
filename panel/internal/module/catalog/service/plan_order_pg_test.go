package service

// 套餐手动排序的 PG 测试：整表重排、列表与目录顺序、新建排最后、对不上的 409、审计。

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/catalog/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func planIDsInOrder(t *testing.T, ctx context.Context, e *env) []uuid.UUID {
	t.Helper()
	rows, err := e.svc.repo.ListPlans(ctx, repo.PlanFilter{})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids
}

func TestReorderPlansRewritesAndOrders(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	a := publishedPlan(t, ctx, e, publishedPlanOpts{})
	b := publishedPlan(t, ctx, e, publishedPlanOpts{})

	cur := planIDsInOrder(t, ctx, e)
	if !slices.Contains(cur, a.ID) || !slices.Contains(cur, b.ID) {
		t.Fatalf("新建的套餐不在列表里: %v", cur)
	}
	// 新建的套餐排在最后（b 在 a 之后）
	if slices.Index(cur, b.ID) <= slices.Index(cur, a.ID) {
		t.Fatalf("新建套餐应排最后: a=%d b=%d", slices.Index(cur, a.ID), slices.Index(cur, b.ID))
	}

	rev := slices.Clone(cur)
	slices.Reverse(rev)
	if err := e.svc.ReorderPlans(ctx, rev); err != nil {
		t.Fatal(err)
	}
	after := planIDsInOrder(t, ctx, e)
	if !slices.Equal(after, rev) {
		t.Fatalf("后台列表顺序没按新顺序: %v want %v", after, rev)
	}
	// 排序号是 10、20、30…
	rows, _ := e.svc.repo.ListPlans(ctx, repo.PlanFilter{})
	for i, r := range rows {
		if r.SortOrder != (i+1)*10 {
			t.Fatalf("第 %d 个套餐 sort_order=%d，应为 %d", i, r.SortOrder, (i+1)*10)
		}
	}
	// 排序不动 row_version（不让正在编辑的人撞乐观锁）
	d, _ := e.svc.GetPlan(ctx, a.ID)
	if d.RowVersion != a.RowVersion {
		t.Fatalf("row_version 被改了: %d → %d", a.RowVersion, d.RowVersion)
	}
	// 审计
	if n := scanInt64(t, ctx, e, `SELECT COUNT(*)::bigint FROM audit_events WHERE action = ?`, ActionPlanOrder); n < 1 {
		t.Fatalf("没有 plan.order 审计: n=%d", n)
	}
}

func TestReorderPlansRejectsMismatch(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	publishedPlan(t, ctx, e, publishedPlanOpts{})
	publishedPlan(t, ctx, e, publishedPlanOpts{})
	cur := planIDsInOrder(t, ctx, e)

	var ee *errs.Error
	// 少一个 → 409
	if err := e.svc.ReorderPlans(ctx, cur[:len(cur)-1]); !errors.As(err, &ee) || ee.Code != errs.Conflict {
		t.Fatalf("少一个应 409，得到 %v", err)
	}
	// 多一个不存在的 → 409
	if err := e.svc.ReorderPlans(ctx, append(slices.Clone(cur), uuid.New())); !errors.As(err, &ee) || ee.Code != errs.Conflict {
		t.Fatalf("多一个应 409，得到 %v", err)
	}
	// 重复 → 422
	dup := append(slices.Clone(cur), cur[0])
	if err := e.svc.ReorderPlans(ctx, dup); !errors.As(err, &ee) || ee.Code != errs.ValidationFailed {
		t.Fatalf("重复应 422，得到 %v", err)
	}
	// 空 → 422
	if err := e.svc.ReorderPlans(ctx, nil); !errors.As(err, &ee) || ee.Code != errs.ValidationFailed {
		t.Fatalf("空应 422，得到 %v", err)
	}
	// 失败不改顺序
	if after := planIDsInOrder(t, ctx, e); !slices.Equal(after, cur) {
		t.Fatalf("失败后顺序被改了")
	}
}
