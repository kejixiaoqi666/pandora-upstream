package service

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 读：按节点用户号、日期、来源、目标筛；新的在前；缺口只带这个账号用过的服务器。
func TestListDailyFiltersAndScopesGapsPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	end := e.now.Add(-10 * time.Minute)
	w := window(end,
		bucket(7, "203.0.113.9", "a.example.com", 3, 1, end),
		bucket(7, "203.0.113.10", "b.test", 2, 0, end),
		bucket(8, "203.0.113.9", "a.example.com", 5, 0, end), // 别的账号
	)
	w.Gaps = []Gap{{Reason: "disk_full", Lost: 11}}
	if _, err := e.svc.IngestAccess(ctx, server, Report{Windows: []Window{w}}); err != nil {
		t.Fatal(err)
	}
	// 另一台服务器上只有缺口、这个账号没用过：它的缺口不该出现在结果里。
	var other uuid.UUID
	if err := e.row(ctx, `INSERT INTO servers (name) VALUES (?) RETURNING id`, "acc-other-"+uuid.NewString()[:8]).Scan(&other); err != nil {
		t.Fatal(err)
	}
	otherWin := window(end)
	otherWin.Gaps = []Gap{{Reason: "disk_error", Lost: 99}}
	if _, err := e.svc.IngestAccess(ctx, other, Report{Windows: []Window{otherWin}}); err != nil {
		t.Fatal(err)
	}
	day := end.Add(-time.Nanosecond).UTC().Truncate(24 * time.Hour)
	q := DailyQuery{NodeUIDs: []int64{7}, From: day, To: day, Limit: 50}

	page, err := e.svc.ListDaily(ctx, q)
	if err != nil || page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("账号 7 应有 2 行：%+v %v", page, err)
	}
	for _, it := range page.Items {
		if it.NodeUID != 7 {
			t.Fatalf("混进了别的账号：%+v", it)
		}
	}
	if len(page.Gaps) != 1 || page.Gaps[0].Reason != "disk_full" || page.Gaps[0].Lost != 11 || page.Gaps[0].ServerID != server {
		t.Fatalf("缺口不对：%+v", page.Gaps)
	}

	q.Src = "203.0.113.10"
	if page, _ = e.svc.ListDaily(ctx, q); page.Total != 1 || page.Items[0].Dst != "b.test" {
		t.Fatalf("按来源筛：%+v", page)
	}
	q.Src, q.Dst = "", "EXAMPLE"
	if page, _ = e.svc.ListDaily(ctx, q); page.Total != 1 || page.Items[0].Dst != "a.example.com" {
		t.Fatalf("目标包含匹配不分大小写：%+v", page)
	}
	q.Dst = "100%"
	if page, _ = e.svc.ListDaily(ctx, q); page.Total != 0 {
		t.Fatalf("通配符要转义：%+v", page)
	}
	q.Dst = ""
	q.From, q.To = day.AddDate(0, 0, 1), day.AddDate(0, 0, 2)
	if page, _ = e.svc.ListDaily(ctx, q); page.Total != 0 || len(page.Gaps) != 0 {
		t.Fatalf("范围外应为空：%+v", page)
	}
	if page, err = e.svc.ListDaily(ctx, DailyQuery{From: day, To: day, Limit: 10}); err != nil || len(page.Items) != 0 {
		t.Fatalf("没有节点用户号应返回空页：%+v %v", page, err)
	}
}

func TestListDailyRejectsBadQueries(t *testing.T) {
	e, ctx, _ := newEnv(t)
	day := e.now.UTC().Truncate(24 * time.Hour)
	good := DailyQuery{NodeUIDs: []int64{7}, From: day, To: day, Limit: 10}
	cases := map[string]func(q *DailyQuery){
		"结束早于开始":   func(q *DailyQuery) { q.To = day.AddDate(0, 0, -1) },
		"跨度超 31 天": func(q *DailyQuery) { q.From = day.AddDate(0, 0, -31) },
		"没有日期":     func(q *DailyQuery) { q.From = time.Time{} },
		"页大小为 0":   func(q *DailyQuery) { q.Limit = 0 },
		"页太大":      func(q *DailyQuery) { q.Limit = 201 },
		"翻太深":      func(q *DailyQuery) { q.Offset = MaxQueryOffset + 1 },
		"来源不是 IP":  func(q *DailyQuery) { q.Src = "not-an-ip" },
		"订阅太多": func(q *DailyQuery) {
			q.NodeUIDs = make([]int64, MaxQueryNodeUIDs+1)
		},
	}
	for name, mutate := range cases {
		q := good
		mutate(&q)
		_, err := e.svc.ListDaily(ctx, q)
		var ee *errs.Error
		if !errors.As(err, &ee) || ee.Code != errs.ValidationFailed {
			t.Errorf("%s：应回 422，得 %v", name, err)
		}
	}
}
