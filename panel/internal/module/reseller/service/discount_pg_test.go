package service

// 专属折扣（00150）：后台给某位分销商设了就按它开、续、显示；改回跟统一折扣后回到后台设置的值。

import (
	"context"
	"errors"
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
		if err := e.svc.Approve(actx, app.ID, ApproveInput{}); err != nil {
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

	// 设 1500（8.5 折，比统一少优惠）：开、续、总览都按它；别的分销商不受影响
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(1500)}); err != nil {
		t.Fatal(err)
	}
	if got := open(uctx); got != 1500 {
		t.Fatalf("专属折扣开通 got %d", got)
	}
	if got := renew(uctx); got != 1500 {
		t.Fatalf("专属折扣续费 got %d", got)
	}
	if got := myDiscount(uctx); got != 1500 {
		t.Fatalf("总览应显示生效折扣 1500，got %d", got)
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
			if m.DiscountBP == nil || *m.DiscountBP != 1500 {
				t.Fatalf("后台列表专属折扣 %v", m.DiscountBP)
			}
		case other:
			if m.DiscountBP != nil {
				t.Fatalf("没设的应为 nil，got %d", *m.DiscountBP)
			}
		}
	}

	// 手动改也不能比统一折扣更优惠（用户 11-30 定，后台样稿 Q11，与通过申请同一个校验）：2001、3000 都在库约束 0–9000 之内，
	// 但比统一 2000 更优惠，422 且不改；-1、9001 同样 422；正好等于统一折扣可以
	n := len(e.audit.actions)
	for _, bad := range []int{2001, 3000, -1, 9001} {
		if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(bad)}); codeOf(err) != errs.ValidationFailed {
			t.Fatalf("折扣 %d 应 422，got %v", bad, err)
		}
	}
	if got := open(uctx); got != 1500 || len(e.audit.actions) != n {
		t.Fatalf("422 后不该改也不该审计，got %d，审计 %d → %d", got, n, len(e.audit.actions))
	}
	if err := e.svc.AdminUpdateReseller(actx, other, ResellerUpdate{Discount: bp(2000)}); err != nil {
		t.Fatalf("等于统一折扣应允许，got %v", err)
	}
	// 同值不写审计
	n = len(e.audit.actions)
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(1500)}); err != nil {
		t.Fatal(err)
	}
	if len(e.audit.actions) != n {
		t.Fatal("同值不该写审计")
	}

	// 统一折扣调低到 1000：库里的 1500 不改，但结算取专属与统一里不那么优惠的一个，按 1000（审查 S1）；
	// 下次改专属折扣时要满足新的统一折扣
	e.settings.cfg.DiscountBP = 1000
	if got := open(uctx); got != 1000 {
		t.Fatalf("专属 1500 比统一 1000 更优惠，应按统一 1000 算，got %d", got)
	}
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(1200)}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("统一调到 1000 后再设 1200 应 422，got %v", err)
	}
	// 只改备注不带折扣、或把现有的 1500 原样带回同时改上限（弹窗两项一起提交）：都不拦，只拦改动
	note := "只改备注"
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Note: &note}); err != nil {
		t.Fatalf("只改备注不该被折扣校验拦，got %v", err)
	}
	limit := 40
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(1500), DailyLimit: &DailyLimitUpdate{N: &limit}}); err != nil {
		t.Fatalf("原样带回存量折扣不该拦，got %v", err)
	}
	// 统一折扣又调回 1800：专属 1500 不比它优惠，专属重新生效
	e.settings.cfg.DiscountBP = 1800
	if got := open(uctx); got != 1500 {
		t.Fatalf("统一 1800 时应按专属 1500，got %d", got)
	}
	e.settings.cfg.DiscountBP = 1000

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
	if discountAudits != 3 {
		t.Fatalf("设两次（含另一位）、清一次应各一条审计，got %d", discountAudits)
	}
	// 用户端会话改不了
	if err := e.svc.AdminUpdateReseller(uctx, user, ResellerUpdate{Discount: bp(9000)}); codeOf(err) != errs.Forbidden {
		t.Fatalf("用户端会话改折扣应 403，got %v", err)
	}
}

// 通过申请时同时定专属折扣与每天上限（用户 11-30 定）：折扣 0 到统一折扣，不能比统一折扣更优惠；上限 1–2000。
// 超范围 422，申请仍待审、不建分销商；合法的写进分销商，开通、总览、后台列表都按它；之后能单独改上限、改回跟统一。
func TestApproveWithOwnTerms(t *testing.T) {
	e := newEnv(t) // 统一折扣 2000（8 折），统一上限 200
	user, admin := e.newUser(), e.newUser()
	uctx, actx := asUser(e.ctx, user), asAdmin(e.ctx, admin)
	app, err := e.svc.Apply(uctx, ApplyInput{Contact: "x"})
	if err != nil {
		t.Fatal(err)
	}
	n := func(v int) *int { return &v }

	// 2001、3000 都在 00150 的 0–9000 之内，但比统一折扣 2000 更优惠，必须拒；-1 低于下限
	for _, bad := range []ApproveInput{{DiscountBP: n(2001)}, {DiscountBP: n(3000)}, {DiscountBP: n(-1)}, {DailyLimit: n(0)}, {DailyLimit: n(2001)}} {
		if err := e.svc.Approve(actx, app.ID, bad); codeOf(err) != errs.ValidationFailed {
			t.Fatalf("%+v 应 422，got %v", bad, err)
		}
	}
	if _, err := e.svc.MyReseller(uctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Open(uctx, OpenInput{PlanID: uuid.New(), PriceID: uuid.New(), Count: 1}, nil); !errors.Is(err, errNotReseller) {
		t.Fatalf("422 后不该建分销商，got %v", err)
	}

	// 折扣 1500（比统一少优惠）、上限 30
	if err := e.svc.Approve(actx, app.ID, ApproveInput{DiscountBP: n(1500), DailyLimit: n(30)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Open(uctx, OpenInput{PlanID: uuid.New(), PriceID: uuid.New(), Count: 1}, nil); err != nil {
		t.Fatal(err)
	}
	got := e.orders.opened[len(e.orders.opened)-1]
	if got.DiscountBP != 1500 || got.DailyLimit != 30 {
		t.Fatalf("开通应按专属 1500 / 30，got %d / %d", got.DiscountBP, got.DailyLimit)
	}
	me, err := e.svc.MyReseller(uctx)
	if err != nil {
		t.Fatal(err)
	}
	if me.DiscountBP != 1500 || me.DailyLimit != 30 {
		t.Fatalf("总览应显示专属 1500 / 30，got %d / %d", me.DiscountBP, me.DailyLimit)
	}
	page, err := e.svc.AdminResellers(actx, "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Items {
		if m.UserID == user && (m.DiscountBP == nil || *m.DiscountBP != 1500 || m.DailyLimit == nil || *m.DailyLimit != 30) {
			t.Fatalf("后台列表应带专属 1500 / 30，got %v / %v", m.DiscountBP, m.DailyLimit)
		}
	}

	// 改上限：超范围 422；改成 80 写一条审计；改回跟统一后按统一 200
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{DailyLimit: &DailyLimitUpdate{N: n(2001)}}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("上限 2001 应 422，got %v", err)
	}
	before := len(e.audit.actions)
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{DailyLimit: &DailyLimitUpdate{N: n(80)}}); err != nil {
		t.Fatal(err)
	}
	if len(e.audit.actions) != before+1 || e.audit.actions[before] != ActionDailyLimitChanged {
		t.Fatalf("改上限应写一条审计，got %v", e.audit.actions[before:])
	}
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{DailyLimit: &DailyLimitUpdate{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Open(uctx, OpenInput{PlanID: uuid.New(), PriceID: uuid.New(), Count: 1}, nil); err != nil {
		t.Fatal(err)
	}
	if got := e.orders.opened[len(e.orders.opened)-1]; got.DailyLimit != 200 || got.DiscountBP != 1500 {
		t.Fatalf("上限改回统一后应 200、折扣不动 1500，got %d / %d", got.DailyLimit, got.DiscountBP)
	}
}

// 通过时不带条件：折扣、上限都跟统一值，统一值以后改了跟着变；正好等于统一折扣也允许。
func TestApproveDefaultsFollowUnified(t *testing.T) {
	e := newEnv(t)
	a, b, admin := e.newUser(), e.newUser(), e.newUser()
	actx := asAdmin(e.ctx, admin)
	for i, id := range []uuid.UUID{a, b} {
		app, err := e.svc.Apply(asUser(e.ctx, id), ApplyInput{Contact: "x"})
		if err != nil {
			t.Fatal(err)
		}
		in := ApproveInput{}
		if i == 1 {
			own := 1500 // 比统一 2000 不优惠，允许
			in.DiscountBP = &own
		}
		if err := e.svc.Approve(actx, app.ID, in); err != nil {
			t.Fatal(err)
		}
	}
	e.settings.cfg.DiscountBP, e.settings.cfg.DailyLimit = 1800, 50
	if _, err := e.svc.Open(asUser(e.ctx, a), OpenInput{PlanID: uuid.New(), PriceID: uuid.New(), Count: 1}, nil); err != nil {
		t.Fatal(err)
	}
	if got := e.orders.opened[len(e.orders.opened)-1]; got.DiscountBP != 1800 || got.DailyLimit != 50 {
		t.Fatalf("没带条件的应跟统一的新值 1800 / 50，got %d / %d", got.DiscountBP, got.DailyLimit)
	}
	if _, err := e.svc.Open(asUser(e.ctx, b), OpenInput{PlanID: uuid.New(), PriceID: uuid.New(), Count: 1}, nil); err != nil {
		t.Fatal(err)
	}
	if got := e.orders.opened[len(e.orders.opened)-1]; got.DiscountBP != 1500 || got.DailyLimit != 50 {
		t.Fatalf("带了折扣的按专属 1500、上限跟统一 50，got %d / %d", got.DiscountBP, got.DailyLimit)
	}
}
