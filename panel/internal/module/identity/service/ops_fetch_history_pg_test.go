package service

import (
	"context"
	"errors"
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

// 与「节点访问」同口径：IP 只给打码串和令牌，令牌只有本人能经 reveal 解开；每次查询写一条审计，审计里没有 IP 与客户端。
func TestPGUserSubFetchesMasksIPAndAuditsTheQuery(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	u := e.mkUser(t, ctx, uniqEmail(t, "sfm"), "Passw0rdLong1").ID
	fs.userFetches = []FetchRecord{{IP: "203.0.113.9", UserAgent: "clash-verge/v2", Result: "ok"}}
	actx := asAdmin(ctx, uuid.New())

	page, err := e.svc.UserSubFetches(actx, u, UserFetchQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].IPMasked != "203.0.*.*" || page.Items[0].Reveal == "" {
		t.Fatalf("应只给打码串与令牌：%+v", page.Items)
	}
	rev, err := e.svc.TraceReveal(actx, page.Items[0].Reveal)
	if err != nil || rev.IP != "203.0.113.9" {
		t.Fatalf("令牌应能解开明文 IP：%+v %v", rev, err)
	}
	if _, err := e.svc.TraceReveal(asAdmin(ctx, uuid.New()), page.Items[0].Reveal); err == nil {
		t.Fatal("别的管理员的令牌应解不开")
	}
	if n := e.auditCount(ctx, "security.sub_fetches_viewed", u); n != 1 {
		t.Fatalf("每次查询写一条审计，得 %d", n)
	}
	var data string
	if err := e.row(ctx, `SELECT data::text FROM audit_events WHERE action = 'security.sub_fetches_viewed' AND resource_id = ?`, u).Scan(&data); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"203.0.113.9", "clash-verge"} {
		if contains(data, leak) {
			t.Fatalf("审计里不该有 %q：%s", leak, data)
		}
	}
}

// failingSubFetchAudit 让查询审计写失败，其余审计照走真实现。
type failingSubFetchAudit struct{ auditOps }

func (failingSubFetchAudit) RecordSubFetchView(context.Context, uuid.UUID, map[string]any) error {
	return errors.New("audit down")
}

// 审计写不进去就不给数据（fail closed）；读拉取日志失败也不写审计。
func TestPGUserSubFetchesFailClosed(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	u := e.mkUser(t, ctx, uniqEmail(t, "sff"), "Passw0rdLong1").ID
	fs.userFetches = []FetchRecord{{IP: "203.0.113.9", Result: "ok"}}
	actx := asAdmin(ctx, uuid.New())

	fs.historyErr = errors.New("db down")
	if _, err := e.svc.UserSubFetches(actx, u, UserFetchQuery{Limit: 10}); err == nil {
		t.Fatal("读失败应返回错误")
	}
	if n := e.auditCount(ctx, "security.sub_fetches_viewed", u); n != 0 {
		t.Fatalf("没给出数据就不该写审计，得 %d", n)
	}
	fs.historyErr = nil
	e.svc.ops = failingSubFetchAudit{e.svc.ops}
	page, err := e.svc.UserSubFetches(actx, u, UserFetchQuery{Limit: 10})
	if err == nil || len(page.Items) != 0 {
		t.Fatalf("审计写失败应拒绝且不给数据：%+v %v", page, err)
	}
}
