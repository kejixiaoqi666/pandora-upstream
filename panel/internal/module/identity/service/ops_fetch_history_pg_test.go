package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 订阅记录：空日期按最近 30 天（含今天），结束日期往后推一天作开区间；日期颠倒、超过一年、没登录、账号不存在都拒绝。
func TestPGUserSubFetchesRangeAndGuards(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	u := e.mkUser(t, ctx, uniqEmail(t, "sf"), "Passw0rdLong1").ID
	fs.userFetches = []FetchRecord{{IP: "203.0.113.9", Result: "ok"}}
	actx := asAdmin(ctx, uuid.New())

	page, err := e.svc.UserSubFetches(actx, u, UserFetchQuery{Limit: 20, Offset: 40})
	if err != nil {
		t.Fatal(err)
	}
	from, to := fs.historyArgs[0].(time.Time), fs.historyArgs[1].(time.Time)
	if to.Sub(from) != 30*24*time.Hour || page.To.AddDate(0, 0, 1) != to || page.From != from {
		t.Fatalf("默认范围不对：from=%v to=%v page=%v..%v", from, to, page.From, page.To)
	}
	if fs.historyArgs[2] != 20 || fs.historyArgs[3] != 40 || page.Total != 1 || len(page.Items) != 1 {
		t.Fatalf("翻页参数或结果不对：%v %+v", fs.historyArgs, page)
	}

	d := func(s string) time.Time { v, _ := time.Parse(time.DateOnly, s); return v }
	if _, err := e.svc.UserSubFetches(actx, u, UserFetchQuery{From: d("2026-11-01"), To: d("2026-11-03")}); err != nil {
		t.Fatal(err)
	}
	if got := fs.historyArgs[1].(time.Time); !got.Equal(d("2026-11-04")) {
		t.Fatalf("结束日期应含当天：%v", got)
	}
	for name, q := range map[string]UserFetchQuery{
		"颠倒":   {From: d("2026-11-05"), To: d("2026-11-01")},
		"超过一年": {From: d("2025-01-01"), To: d("2026-11-01")},
	} {
		if _, err := e.svc.UserSubFetches(actx, u, q); errs.As(err) == nil || errs.As(err).Code != errs.ValidationFailed {
			t.Fatalf("%s 应被拒：%v", name, err)
		}
	}
	if _, err := e.svc.UserSubFetches(actx, uuid.New(), UserFetchQuery{}); errs.As(err) == nil || errs.As(err).Code != errs.NotFound {
		t.Fatalf("不存在的账号应 404：%v", err)
	}
	if _, err := e.svc.UserSubFetches(ctx, u, UserFetchQuery{}); errs.As(err) == nil || errs.As(err).Code != errs.Unauthorized {
		t.Fatalf("没登录应被拒：%v", err)
	}
}
