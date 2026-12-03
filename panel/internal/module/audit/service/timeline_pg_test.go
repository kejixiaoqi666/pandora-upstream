package service

import (
	"context"
	"slices"
	"testing"

	"github.com/aegispanel/aegis/internal/module/audit/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/google/uuid"
)

func timelineActions(rows []Row) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.Action
	}
	slices.Sort(out)
	return out
}

// 时间线要包含：本人做的、管理员对他做的；排除：别的用户的事件、订阅拉取。
func TestTimelineSubjectAndCategories(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	svc := mustService(t, repo.New(d))

	a, b, admin := uuid.New(), uuid.New(), uuid.New()
	write := func(c context.Context, action string, target *uuid.UUID) {
		t.Helper()
		e := Event{Action: action}
		if target != nil {
			e.ResourceType, e.ResourceID = "user", target
		}
		if err := svc.Write(c, e); err != nil {
			t.Fatal(err)
		}
	}
	ctxA := reqCtx(ctx, a, authn.AudiencePublic)
	ctxB := reqCtx(ctx, b, authn.AudiencePublic)
	ctxAdmin := reqCtx(ctx, admin, authn.AudienceAdmin)

	write(ctxA, "user.login", nil)
	write(ctxA, "order.created", nil)
	write(ctxA, "ticket.reply", nil)
	write(ctxA, "withdrawal.requested", nil)
	write(ctxA, "subscription.link_rotated", nil)
	write(ctxA, "subscription.fetch", nil) // 订阅拉取不进时间线
	write(ctxB, "order.created", nil)      // 别人的
	write(ctxB, "user.login", nil)
	write(ctxAdmin, "balance.adjusted", &a)  // 管理员对 A 的操作
	write(ctxAdmin, "user.note_changed", &b) // 管理员对 B 的操作

	rows, total, err := svc.Timeline(ctx, a, "", Page{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"balance.adjusted", "order.created", "subscription.link_rotated", "ticket.reply", "user.login", "withdrawal.requested"}
	if got := timelineActions(rows); !slices.Equal(got, want) || total != int64(len(want)) {
		t.Fatalf("全部 = %v（total %d），要 %v", got, total, want)
	}

	cases := map[string][]string{
		TimelineSecurity:     {"user.login"},
		TimelineOrders:       {"balance.adjusted", "order.created"},
		TimelineSubscription: {"subscription.link_rotated"},
		TimelineTickets:      {"ticket.reply"},
		TimelineMoney:        {"withdrawal.requested"},
		TimelineAdmin:        {"balance.adjusted"},
	}
	for cat, wantActions := range cases {
		rows, total, err := svc.Timeline(ctx, a, cat, Page{Limit: 50})
		if err != nil {
			t.Fatalf("%s: %v", cat, err)
		}
		if got := timelineActions(rows); !slices.Equal(got, wantActions) || total != int64(len(wantActions)) {
			t.Errorf("%s = %v（total %d），要 %v", cat, got, total, wantActions)
		}
	}
	for _, r := range rows {
		if r.Action == "balance.adjusted" && r.ActorKind != "admin" {
			t.Errorf("管理员操作的 actor_kind = %q", r.ActorKind)
		}
	}

	if _, _, err := svc.Timeline(ctx, a, "nope", Page{Limit: 50}); err == nil {
		t.Error("不认识的类别应回错误")
	}
}

// 分页不丢不重。
func TestTimelinePaging(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	svc := mustService(t, repo.New(d))

	u := uuid.New()
	uctx := reqCtx(ctx, u, authn.AudiencePublic)
	const n = 7
	for range n {
		if err := svc.Write(uctx, Event{Action: "order.created"}); err != nil {
			t.Fatal(err)
		}
	}

	seen := map[uuid.UUID]bool{}
	for off := 0; off < n; off += 3 {
		rows, total, err := svc.Timeline(ctx, u, "", Page{Limit: 3, Offset: off})
		if err != nil {
			t.Fatal(err)
		}
		if total != n {
			t.Fatalf("total = %d", total)
		}
		for _, r := range rows {
			if seen[r.ID] {
				t.Fatalf("第 %d 页的 %s 重复出现", off/3, r.ID)
			}
			seen[r.ID] = true
		}
	}
	if len(seen) != n {
		t.Fatalf("共取到 %d 条，要 %d", len(seen), n)
	}
}
