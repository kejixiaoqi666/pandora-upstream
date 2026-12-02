package service

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// fakeNodeAccess 记下收到的查询，回预置的一页。
type fakeNodeAccess struct {
	page  accesssvc.DailyPage
	err   error
	calls []accesssvc.DailyQuery
}

func (f *fakeNodeAccess) ListDaily(_ context.Context, q accesssvc.DailyQuery) (accesssvc.DailyPage, error) {
	f.calls = append(f.calls, q)
	return f.page, f.err
}

func nodeAccessPage() accesssvc.DailyPage {
	day := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	return accesssvc.DailyPage{
		Total: 1,
		Items: []accesssvc.Daily{{
			ServerID: uuid.New(), NodeUID: 7, Day: day, Src: netip.MustParseAddr("203.0.113.9"), Inbound: "in-1",
			Dst: "example.com", Port: 443, Network: "tcp", Conns: 3, Fail: 1, FirstAt: day.Add(time.Hour), LastAt: day.Add(2 * time.Hour),
		}},
		Gaps: []accesssvc.GapDay{{ServerID: uuid.New(), Day: day, Reason: "queue_full", Windows: 1, Lost: 4}},
	}
}

// 管理员查询：IP 只给打码串和令牌，令牌能经溯源总览的 reveal 解开；查询本身写一条审计，审计里没有 IP 和目标。
func TestPGUserNodeAccessMasksIPAndAuditsTheQuery(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	fa := &fakeNodeAccess{page: nodeAccessPage()}
	e.svc.UseOpsNodeAccess(fa)
	u := e.mkUser(t, ctx, uniqEmail(t, "na"), "Passw0rdLong1").ID
	fs.nodeUIDs = map[uuid.UUID][]int64{u: {7, 9}}
	admin := uuid.New()
	actx := asAdmin(ctx, admin)

	page, err := e.svc.UserNodeAccess(actx, u, NodeAccessQuery{Limit: 50, Dst: "example"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fa.calls) != 1 || len(fa.calls[0].NodeUIDs) != 2 || fa.calls[0].Dst != "example" || fa.calls[0].Limit != 50 {
		t.Fatalf("应带着账号的全部节点用户号查：%+v", fa.calls)
	}
	if span := fa.calls[0].To.Sub(fa.calls[0].From); span != 6*24*time.Hour {
		t.Fatalf("缺省应查最近 7 天（含今天），跨度 %v", span)
	}
	if len(page.Items) != 1 || page.Items[0].SrcMasked != "203.0.*.*" || page.Items[0].Token == "" || page.Items[0].Dst != "example.com" || page.Items[0].Conns != 3 {
		t.Fatalf("行内容不对：%+v", page.Items)
	}
	if len(page.Gaps) != 1 || page.Gaps[0].Lost != 4 {
		t.Fatalf("缺口丢了：%+v", page.Gaps)
	}
	rev, err := e.svc.TraceReveal(actx, page.Items[0].Token)
	if err != nil || rev.IP != "203.0.113.9" {
		t.Fatalf("令牌应能解开明文 IP：%+v %v", rev, err)
	}
	if n := e.auditCount(ctx, "security.node_access_viewed", u); n != 1 {
		t.Fatalf("每次查询写一条审计，得 %d", n)
	}
	var data string
	if err := e.row(ctx, `SELECT data::text FROM audit_events WHERE action = 'security.node_access_viewed' AND resource_id = ?`, u).Scan(&data); err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"203.0.113.9", "example.com", "example"} {
		if contains(data, leak) {
			t.Fatalf("审计里不该有 %q：%s", leak, data)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// 别人的令牌解不开；没有登录主体、账号不存在、没装配端口、读失败都不给数据，也不写审计。
func TestPGUserNodeAccessRefusals(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	u := e.mkUser(t, ctx, uniqEmail(t, "na2"), "Passw0rdLong1").ID
	fs.nodeUIDs = map[uuid.UUID][]int64{u: {7}}
	actx := asAdmin(ctx, uuid.New())

	if _, err := e.svc.UserNodeAccess(actx, u, NodeAccessQuery{Limit: 10}); errs.As(err) == nil || errs.As(err).Code != errs.Unavailable {
		t.Fatalf("没装配端口应回 503：%v", err)
	}
	fa := &fakeNodeAccess{page: nodeAccessPage()}
	e.svc.UseOpsNodeAccess(fa)
	if _, err := e.svc.UserNodeAccess(ctx, u, NodeAccessQuery{Limit: 10}); errs.As(err) == nil || errs.As(err).Code != errs.Unauthorized {
		t.Fatalf("没有登录主体应拒绝：%v", err)
	}
	if _, err := e.svc.UserNodeAccess(actx, uuid.New(), NodeAccessQuery{Limit: 10}); errs.As(err) == nil || errs.As(err).Code != errs.NotFound {
		t.Fatalf("账号不存在应 404：%v", err)
	}
	fa.err = errors.New("db down")
	if _, err := e.svc.UserNodeAccess(actx, u, NodeAccessQuery{Limit: 10}); err == nil {
		t.Fatal("读失败应返回错误")
	}
	if n := e.auditCount(ctx, "security.node_access_viewed", u); n != 0 {
		t.Fatalf("没给出数据就不该写审计，得 %d", n)
	}
	fa.err = nil
	page, err := e.svc.UserNodeAccess(actx, u, NodeAccessQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.TraceReveal(asAdmin(ctx, uuid.New()), page.Items[0].Token); err == nil {
		t.Fatal("别的管理员的令牌应解不开")
	}
}

// 入账时并成占位地址 0.0.0.0 的自家中转：显示「自家中转」，不给令牌（没有真地址可解）。
func TestPGUserNodeAccessRelayPlaceholderHasNoToken(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	pg := nodeAccessPage()
	pg.Items[0].Src = accesssvc.RelaySrc
	e.svc.UseOpsNodeAccess(&fakeNodeAccess{page: pg})
	u := e.mkUser(t, ctx, uniqEmail(t, "nr"), "Passw0rdLong1").ID
	fs.nodeUIDs = map[uuid.UUID][]int64{u: {7}}
	page, err := e.svc.UserNodeAccess(asAdmin(ctx, uuid.New()), u, NodeAccessQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].SrcMasked != "自家中转" || page.Items[0].Token != "" {
		t.Fatalf("占位来源应显示自家中转且无令牌：%+v", page.Items)
	}
}
