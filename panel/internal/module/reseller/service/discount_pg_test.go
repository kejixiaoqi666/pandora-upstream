package service

// 专属折扣（00150）：后台给某位分销商设了就按它开、续、显示；改回跟统一折扣后回到后台设置的值。

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestResellerOwnDiscount(t *testing.T) {
	e := newEnv(t) // 统一折扣 2000（8 折）
	user, other, admin := e.newUser(), e.newUser(), e.newUser()
	uctx, octx, actx := asUser(e.ctx, user), asUser(e.ctx, other), asAdmin(e.ctx, admin)
	for _, id := range []uuid.UUID{user, other} {
		app, err := e.svc.Apply(asUser(e.ctx, id), ApplyInput{Contact: "x"})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.svc.Approve(actx, app.ID); err != nil {
			t.Fatal(err)
		}
	}
	link := "https://sub.example.test/abc/KNOWNTOKEN0123456789"
	e.subs.links[link] = uuid.New()

	bp := func(n int) *DiscountUpdate { return &DiscountUpdate{BP: &n} }
	open := func(ctx2 context.Context) int {
		t.Helper()
		if _, err := e.svc.Open(ctx2, OpenInput{PlanID: uuid.New(), PriceID: uuid.New(), Count: 1}, nil); err != nil {
			t.Fatal(err)
		}
		return e.orders.opened[len(e.orders.opened)-1].DiscountBP
	}
	renew := func(ctx2 context.Context) int {
		t.Helper()
		if _, err := e.svc.Renew(ctx2, RenewInput{Links: []string{link}}, nil); err != nil {
			t.Fatal(err)
		}
		return e.orders.renewed[len(e.orders.renewed)-1].DiscountBP
	}
	myDiscount := func(ctx2 context.Context) int {
		t.Helper()
		me, err := e.svc.MyReseller(ctx2)
		if err != nil {
			t.Fatal(err)
		}
		return me.DiscountBP
	}

	// 没设：跟统一折扣
	if got := open(uctx); got != 2000 {
		t.Fatalf("没设专属折扣应按统一 2000，got %d", got)
	}

	// 设 3000（7 折）：开、续、总览都按它；别的分销商不受影响
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(3000)}); err != nil {
		t.Fatal(err)
	}
	if got := open(uctx); got != 3000 {
		t.Fatalf("专属折扣开通 got %d", got)
	}
	if got := renew(uctx); got != 3000 {
		t.Fatalf("专属折扣续费 got %d", got)
	}
	if got := myDiscount(uctx); got != 3000 {
		t.Fatalf("总览应显示生效折扣 3000，got %d", got)
	}
	if got := open(octx); got != 2000 {
		t.Fatalf("别的分销商仍按统一折扣，got %d", got)
	}
	if got := myDiscount(octx); got != 2000 {
		t.Fatalf("别的分销商总览 got %d", got)
	}
	page, err := e.svc.AdminResellers(actx, "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Items {
		switch m.UserID {
		case user:
			if m.DiscountBP == nil || *m.DiscountBP != 3000 {
				t.Fatalf("后台列表专属折扣 %v", m.DiscountBP)
			}
		case other:
			if m.DiscountBP != nil {
				t.Fatalf("没设的应为 nil，got %d", *m.DiscountBP)
			}
		}
	}

	// 统一折扣改了：设了专属的不跟着变
	e.settings.cfg.DiscountBP = 1000
	if got := open(uctx); got != 3000 {
		t.Fatalf("统一折扣改动不该影响专属折扣，got %d", got)
	}

	// 同值不写审计；超范围 422 且不改
	n := len(e.audit.actions)
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(3000)}); err != nil {
		t.Fatal(err)
	}
	if len(e.audit.actions) != n {
		t.Fatal("同值不该写审计")
	}
	for _, bad := range []int{-1, 9001} {
		if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(bad)}); codeOf(err) != errs.ValidationFailed {
			t.Fatalf("折扣 %d 应 422，got %v", bad, err)
		}
	}
	if got := open(uctx); got != 3000 {
		t.Fatalf("422 后不该改，got %d", got)
	}

	// 改回跟统一折扣：按现在的统一值 1000
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: &DiscountUpdate{}}); err != nil {
		t.Fatal(err)
	}
	if got := open(uctx); got != 1000 {
		t.Fatalf("改回统一后应按 1000，got %d", got)
	}
	discountAudits := 0
	for _, a := range e.audit.actions {
		if a == ActionDiscountChanged {
			discountAudits++
		}
	}
	if discountAudits != 2 {
		t.Fatalf("设一次、清一次应各一条审计，got %d", discountAudits)
	}
	// 用户端会话改不了
	if err := e.svc.AdminUpdateReseller(uctx, user, ResellerUpdate{Discount: bp(9000)}); codeOf(err) != errs.Forbidden {
		t.Fatalf("用户端会话改折扣应 403，got %v", err)
	}
}
