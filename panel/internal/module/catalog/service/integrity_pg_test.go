package service

import (
	"slices"
	"testing"
)

// 套餐名与额度：名字写 200G 而当前版本是 10 GiB 的算一条；对得上的、名字里没写流量的、草稿（没发布过）的不算。
// 计数是全库的，只比前后差，样例按本例建的 id 找。
func TestCheckPlanNameTrafficPG(t *testing.T) {
	e, ctx := newEnv(t)
	i64 := func(v int64) *int64 { return &v }
	check := func() (int64, []string) {
		t.Helper()
		r, err := e.svc.CheckPlanNameTraffic(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return r.Count, r.Sample
	}
	before, _ := check()

	good := publishedPlan(t, ctx, e, publishedPlanOpts{Name: "整齐 200G 月付", TrafficBytes: i64(200 << 30)})
	publishedPlan(t, ctx, e, publishedPlanOpts{Name: "没写流量"})
	publishedPlan(t, ctx, e, publishedPlanOpts{Name: "草稿 500G", Draft: true})
	if n, s := check(); n != before || slices.Contains(s, good.ID.String()) {
		t.Fatalf("对得上、没写、草稿都不该算：%d → %d %v", before, n, s)
	}

	bad := publishedPlan(t, ctx, e, publishedPlanOpts{Name: "名不副实 200G 月付"}) // 实际 10 GiB
	if n, s := check(); n != before+1 || !slices.Contains(s, bad.ID.String()) {
		t.Fatalf("名字 200G、额度 10 GiB 应多一条且在样例里：%d → %d %v", before, n, s)
	}
}
