package service

// 专属折扣（00150）：后台给某位分销商设了就按它开、续、显示；改回跟统一折扣后回到后台设置的值。

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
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

	// 范围仍是 0–9000（00150 的 CHECK）：-1、9001 都 422、不改不审计
	n := len(e.audit.actions)
	for _, bad := range []int{-1, 9001} {
		if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(bad)}); codeOf(err) != errs.ValidationFailed {
			t.Fatalf("折扣 %d 应 422，got %v", bad, err)
		}
	}
	// 比统一 2000 更优惠的 3000（用户 12-01 改第 71 项：可以，但要确认）：没确认回 409，fields 带当时的统一折扣，不改不审计
	err = e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(3000)})
	mustAboveUnified(t, err, "2000")
	if got := open(uctx); got != 1500 || len(e.audit.actions) != n {
		t.Fatalf("409 后不该改也不该审计，got %d，审计 %d → %d", got, n, len(e.audit.actions))
	}
	// 确认后保存：开、续、总览都按专属 3000；审计带专属折扣、当时的统一折扣与「比统一更优惠、已确认」
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(3000), ConfirmAboveUnified: true}); err != nil {
		t.Fatal(err)
	}
	mustAboveUnifiedAudit(t, e.audit.events[len(e.audit.events)-1], ActionDiscountChanged, 3000, 2000)
	if got := open(uctx); got != 3000 {
		t.Fatalf("确认后开通应按专属 3000，got %d", got)
	}
	if got := renew(uctx); got != 3000 {
		t.Fatalf("确认后续费应按专属 3000，got %d", got)
	}
	if got := myDiscount(uctx); got != 3000 {
		t.Fatalf("总览应显示 3000，got %d", got)
	}
	// 等于统一折扣不用确认，审计不带确认标记
	if err := e.svc.AdminUpdateReseller(actx, other, ResellerUpdate{Discount: bp(2000)}); err != nil {
		t.Fatalf("等于统一折扣不用确认，got %v", err)
	}
	if d := e.audit.events[len(e.audit.events)-1].Data; d["above_unified_confirmed"] != nil {
		t.Fatalf("不比统一更优惠的不该记确认，got %v", d)
	}
	// 同值不写审计
	n = len(e.audit.actions)
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(3000)}); err != nil {
		t.Fatal(err)
	}
	if len(e.audit.actions) != n {
		t.Fatal("同值不该写审计")
	}

	// 统一折扣调低到 1000：专属 3000 照样生效（不再取不那么优惠的一个）
	e.settings.cfg.DiscountBP = 1000
	if got := open(uctx); got != 3000 {
		t.Fatalf("统一调低后专属 3000 照样生效，got %d", got)
	}
	if got := renew(uctx); got != 3000 {
		t.Fatalf("统一调低后续费仍按专属 3000，got %d", got)
	}
	// 只改备注、或把现有的 3000 原样带回同时改上限（弹窗两项一起提交）：不用确认，只问改动
	note := "只改备注"
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Note: &note}); err != nil {
		t.Fatalf("只改备注不该要确认，got %v", err)
	}
	limit := 40
	if err := e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(3000), DailyLimit: &DailyLimitUpdate{N: &limit}}); err != nil {
		t.Fatalf("原样带回存量折扣不该要确认，got %v", err)
	}
	// 改成 1200（比新的统一 1000 更优惠）没确认：409 带新的统一折扣
	mustAboveUnified(t, e.svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: bp(1200)}), "1000")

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
	if discountAudits != 4 {
		t.Fatalf("设 1500、确认 3000、另一位设 2000、清一次应各一条审计，got %d", discountAudits)
	}
	// 用户端会话改不了
	if err := e.svc.AdminUpdateReseller(uctx, user, ResellerUpdate{Discount: bp(9000)}); codeOf(err) != errs.Forbidden {
		t.Fatalf("用户端会话改折扣应 403，got %v", err)
	}
}

// 通过申请时同时定专属折扣与每天上限（用户 11-30 定）：折扣 0–9000，比统一折扣更优惠的要确认（用户 12-01 改第 71 项）；上限 1–2000。
// 超范围 422、没确认 409，申请仍待审、不建分销商；合法的写进分销商，开通、总览、后台列表都按它；之后能单独改上限、改回跟统一。
func TestApproveWithOwnTerms(t *testing.T) {
	e := newEnv(t) // 统一折扣 2000（8 折），统一上限 200
	user, admin := e.newUser(), e.newUser()
	uctx, actx := asUser(e.ctx, user), asAdmin(e.ctx, admin)
	app, err := e.svc.Apply(uctx, ApplyInput{Contact: "x"})
	if err != nil {
		t.Fatal(err)
	}
	n := func(v int) *int { return &v }

	// 超范围 422：折扣 -1、9001，上限 0、2001
	for _, bad := range []ApproveInput{{DiscountBP: n(-1)}, {DiscountBP: n(9001)}, {DailyLimit: n(0)}, {DailyLimit: n(2001)}} {
		if err := e.svc.Approve(actx, app.ID, bad); codeOf(err) != errs.ValidationFailed {
			t.Fatalf("%+v 应 422，got %v", bad, err)
		}
	}
	// 比统一折扣 2000 更优惠的 2001 没确认：409 带统一折扣，申请仍待审
	mustAboveUnified(t, e.svc.Approve(actx, app.ID, ApproveInput{DiscountBP: n(2001)}), "2000")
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

// 通过申请时带比统一更优惠的专属折扣并确认：建分销商、开通按专属算，通过的审计带当时的统一折扣与确认标记。
func TestApproveAboveUnifiedConfirmed(t *testing.T) {
	e := newEnv(t) // 统一折扣 2000
	user, admin := e.newUser(), e.newUser()
	uctx, actx := asUser(e.ctx, user), asAdmin(e.ctx, admin)
	app, err := e.svc.Apply(uctx, ApplyInput{Contact: "x"})
	if err != nil {
		t.Fatal(err)
	}
	own := 3000
	if err := e.svc.Approve(actx, app.ID, ApproveInput{DiscountBP: &own, ConfirmAboveUnified: true}); err != nil {
		t.Fatal(err)
	}
	mustAboveUnifiedAudit(t, e.audit.events[len(e.audit.events)-1], ActionApproved, 3000, 2000)
	if _, err := e.svc.Open(uctx, OpenInput{PlanID: uuid.New(), PriceID: uuid.New(), Count: 1}, nil); err != nil {
		t.Fatal(err)
	}
	if got := e.orders.opened[len(e.orders.opened)-1].DiscountBP; got != 3000 {
		t.Fatalf("开通应按专属 3000，got %d", got)
	}
	// 已通过的申请再带更优惠的折扣、不确认：先回「已经审核过了」，不让管理员先去确认（PR #73 第三轮补审建议 1）
	if err := e.svc.Approve(actx, app.ID, ApproveInput{DiscountBP: &own}); !errors.Is(err, errNotPending) {
		t.Fatalf("已审核过的申请应回「已经审核过了」，got %v", err)
	}
}

// mustAboveUnified 断言是「比统一折扣更优惠、没确认」的 409，fields 带 reason 与当时的统一折扣。
func mustAboveUnified(t *testing.T, err error, unified string) {
	t.Helper()
	e := errs.As(err)
	if e == nil || e.Code != errs.Conflict || e.Fields["reason"] != "discount_above_unified" || e.Fields["unified_discount_bp"] != unified {
		t.Fatalf("应 409 discount_above_unified、统一折扣 %s，got %v", unified, err)
	}
}

// mustAboveUnifiedAudit 断言这条审计记了专属折扣、当时的统一折扣与「比统一更优惠、已确认」。
func mustAboveUnifiedAudit(t *testing.T, ev auditsvc.Event, action string, own, unified int) {
	t.Helper()
	d := ev.Data
	ownKey := "after"
	if action == ActionApproved {
		ownKey = "discount_bp"
	}
	got, _ := d[ownKey].(*int)
	if ev.Action != action || got == nil || *got != own || d["unified_discount_bp"] != unified || d["above_unified_confirmed"] != true {
		t.Fatalf("审计应为 %s、专属 %d、统一 %d、已确认，got %s %v", action, own, unified, ev.Action, d)
	}
}
