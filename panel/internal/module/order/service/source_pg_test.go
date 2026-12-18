package service

import (
	"context"
	"errors"
	"testing"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/google/uuid"
)

type fakeSourceRules struct {
	rules settingssvc.OrderSource
	err   error
}

func (f fakeSourceRules) OrderSource(context.Context) (settingssvc.OrderSource, error) {
	return f.rules, f.err
}

// 建单时按请求头记下单来源：认得的客户端 → client（明细是规则名）；带来源页 → web（明细是域名）；都没有 → api。
// 后台列表能按来源筛，收款提醒的扫描带上来源与券码，当日累计读得到这单。
func TestOrderSourceRecorded(t *testing.T) {
	e, ctx := newEnv(t)
	e.svc.UseOrderSourceRules(fakeSourceRules{rules: settingssvc.OrderSource{ClientUARules: []settingssvc.ClientUARule{{Name: "Clash Verge", Keyword: "clash-verge"}}}})
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	// 同一用户同一套餐只能有一张待付单，三种来源各用一个用户
	u1, u2, u3 := e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx)

	client := e.buyNew(t, ctx, u1, planID, priceID, Checkout{Origin: RequestOrigin{UserAgent: "Clash-Verge/v2.1 (Windows)", Origin: "https://shop.example.com"}})
	web := e.buyNew(t, ctx, u2, planID, priceID, Checkout{Origin: RequestOrigin{UserAgent: "Mozilla/5.0", Referer: "https://Shop.Example.com:8443/plans?x=1"}})
	api := e.buyNew(t, ctx, u3, planID, priceID, Checkout{Origin: RequestOrigin{UserAgent: "curl/8.0", Origin: "null"}})

	want := map[uuid.UUID][2]string{
		client.OrderID: {SourceClient, "Clash Verge"},
		web.OrderID:    {SourceWeb, "shop.example.com"},
		api.OrderID:    {SourceAPI, ""},
	}
	for id, w := range want {
		var src, detail string
		if err := e.row(ctx, "SELECT source, source_detail FROM orders WHERE id = ?", id).Scan(&src, &detail); err != nil {
			t.Fatal(err)
		}
		if src != w[0] || detail != w[1] {
			t.Errorf("订单 %s 来源=%q/%q，期望 %q/%q", id, src, detail, w[0], w[1])
		}
	}

	// 后台列表按来源筛（按用户收窄，避开库里别的单）
	actx := asAdmin(ctx, uuid.New())
	list, err := e.svc.AdminOrders(actx, ListFilter{UserID: &u1, Sources: []string{SourceClient, SourceAPI}})
	if err != nil {
		t.Fatal(err)
	}
	if list.Total != 1 || list.Orders[0].ID != client.OrderID || list.Orders[0].Source != SourceClient || list.Orders[0].SourceDetail != "Clash Verge" {
		t.Fatalf("按 client+api 筛 u1 应只有客户端那单，实际 %+v", list)
	}
	if list, err = e.svc.AdminOrders(actx, ListFilter{UserID: &u2, Sources: []string{SourceClient, SourceAPI}}); err != nil || list.Total != 0 {
		t.Fatalf("网页单不该出现在 client+api 的筛选结果里: total=%d err=%v", list.Total, err)
	}
	if _, err := e.svc.AdminOrders(actx, ListFilter{UserID: &u1, Sources: []string{"bogus"}}); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("不认识的来源应回 ErrUnknownSource，实际 %v", err)
	}

	// 余额付满当场履约：收款提醒的扫描带来源与券码，当日累计读得到它
	saver := e.mkUser(t, ctx)
	e.giveBalance(t, ctx, saver, 3000)
	code := couponCode()
	e.mkCoupon(t, ctx, code, 500)
	paidOrder := e.buyNew(t, ctx, saver, planID, priceID, Checkout{UseBalance: dec("25.00"), CouponCode: code, Origin: RequestOrigin{UserAgent: "clash-verge/v2"}})
	paid, err := e.svc.PaidForNotify(ctx, time.Time{}, uuid.Nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var got *PaidNotice
	for i := range paid {
		if paid[i].OrderID == paidOrder.OrderID {
			got = &paid[i]
		}
	}
	if got == nil {
		t.Fatal("余额付满的单应进通知扫描")
	}
	if got.Source != SourceClient || got.SourceDetail != "Clash Verge" || got.CouponCode != code {
		t.Fatalf("通知素材的来源/券码不对: %q/%q/%q", got.Source, got.SourceDetail, got.CouponCode)
	}
	rows, err := e.svc.FulfilledRetailBetween(ctx, got.FulfilledAt.Add(-time.Second), got.FulfilledAt, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.OrderID == paidOrder.OrderID {
			found = true
			mustEq(t, "当日累计读到的总额", r.Total, dec("25.00"))
		}
	}
	if !found {
		t.Fatal("当日累计应读到这张已履约的零售单")
	}
}

// 读 UA 规则失败不拦下单：按没有规则，带来源页的仍记成网页。
func TestOrderSourceRulesErrorFallsBack(t *testing.T) {
	e, ctx := newEnv(t)
	e.svc.UseOrderSourceRules(fakeSourceRules{err: errors.New("boom")})
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	user := e.mkUser(t, ctx)
	c := e.buyNew(t, ctx, user, planID, priceID, Checkout{Origin: RequestOrigin{UserAgent: "clash-verge/v2", Origin: "https://a.example.com"}})
	var src, detail string
	if err := e.row(ctx, "SELECT source, source_detail FROM orders WHERE id = ?", c.OrderID).Scan(&src, &detail); err != nil {
		t.Fatal(err)
	}
	if src != SourceWeb || detail != "a.example.com" {
		t.Fatalf("规则读失败时应按网页记，实际 %q/%q", src, detail)
	}
}
