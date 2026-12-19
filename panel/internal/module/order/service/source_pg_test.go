package service

import (
	"errors"
	"testing"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/google/uuid"
)

// 建单按请求头记下单来源并落库；后台列表按来源筛；收款提醒的读口带上来源与券码。
func TestOrderSourceRecordedPG(t *testing.T) {
	e, ctx := newEnv(t)
	e.svc.UseOrderSourceRules(&fakeSourceRules{rules: []settingssvc.ClientUARule{{Name: "Clash Verge", Keyword: "clash-verge"}}})
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	// 同一用户同一套餐只能有一张待付单，几种来源各用一个用户
	u1, u2, u3, u4 := e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx)
	client := e.buyNew(t, ctx, u1, planID, priceID, Checkout{Origin: RequestOrigin{UserAgent: "Clash-Verge/v2.1 (Windows)", Origin: "https://shop.example.com"}})
	web := e.buyNew(t, ctx, u2, planID, priceID, Checkout{Origin: RequestOrigin{UserAgent: "Mozilla/5.0", Referer: "https://Shop.Example.com:8443/plans?x=1"}})
	api := e.buyNew(t, ctx, u3, planID, priceID, Checkout{Origin: RequestOrigin{UserAgent: "curl/8.0"}})
	topup, err := e.svc.CreateTopup(asUser(ctx, u4), TopupInput{Amount: dec("12.00"), Origin: RequestOrigin{Origin: "https://pay.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID][2]string{
		client.OrderID: {SourceClient, "Clash Verge"},
		web.OrderID:    {SourceWeb, "shop.example.com"},
		api.OrderID:    {SourceAPI, ""},
		topup.OrderID:  {SourceWeb, "pay.example.com"},
	}
	for id, w := range want {
		var src, detail string
		if err := e.row(ctx, "SELECT source, source_detail FROM orders WHERE id = ?", id).Scan(&src, &detail); err != nil {
			t.Fatal(err)
		}
		if src != w[0] || detail != w[1] {
			t.Errorf("订单 %s 来源 %q/%q，期望 %q/%q", id, src, detail, w[0], w[1])
		}
	}

	actx := asAdmin(ctx, uuid.New())
	list, err := e.svc.AdminOrders(actx, ListFilter{UserID: &u1, Sources: []string{SourceClient, SourceAPI}})
	if err != nil {
		t.Fatal(err)
	}
	if list.Total != 1 || list.Orders[0].ID != client.OrderID || list.Orders[0].Source != SourceClient || list.Orders[0].SourceDetail != "Clash Verge" {
		t.Fatalf("按 client+api 筛 u1 应只有客户端那单，实际 %+v", list)
	}
	if list, err = e.svc.AdminOrders(actx, ListFilter{UserID: &u2, Sources: []string{SourceClient, SourceAPI}}); err != nil || list.Total != 0 {
		t.Fatalf("网页单不该出现在 client+api 的筛选里：total=%d err=%v", list.Total, err)
	}
	if _, err := e.svc.AdminOrders(actx, ListFilter{UserID: &u1, Sources: []string{"bogus"}}); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("不认识的来源应回 ErrUnknownSource，实际 %v", err)
	}

	// 余额加券付满、当场履约：收款提醒的读口带来源与券码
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
		t.Fatal("余额付满的单应进收款提醒的读口")
	}
	if got.Source != SourceClient || got.SourceDetail != "Clash Verge" || got.CouponCode != code {
		t.Fatalf("来源与券码不对：%q/%q/%q", got.Source, got.SourceDetail, got.CouponCode)
	}
}

// 今日累计的读口上界带 id：同一时刻履约的两张单，上界停在前一张时不读进后一张（只按 fulfilled_at <= to 截会多算一张）。
func TestFulfilledRetailUpToTieBoundPG(t *testing.T) {
	e, ctx := newEnv(t)
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	ids := make([]uuid.UUID, 2)
	for i := range ids {
		u := e.mkUser(t, ctx)
		e.giveBalance(t, ctx, u, 3000)
		ids[i] = e.buyNew(t, ctx, u, planID, priceID, Checkout{UseBalance: dec("30.00")}).OrderID
	}
	at := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
	e.mustExec(t, ctx, `UPDATE orders SET fulfilled_at = ? WHERE id IN ?`, at, ids)
	first, second := ids[0], ids[1]
	if second.String() < first.String() {
		first, second = second, first
	}
	from := at.Add(-time.Hour)

	rows, err := e.svc.FulfilledRetailUpTo(ctx, from, at, first, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].OrderID != first {
		t.Fatalf("上界停在前一张：应只读到它，实际 %+v", rows)
	}
	mustEq(t, "总额", rows[0].Total, dec("30.00"))
	if rows, err = e.svc.FulfilledRetailUpTo(ctx, from, at, second, 100); err != nil || len(rows) != 2 || rows[0].OrderID != first || rows[1].OrderID != second {
		t.Fatalf("上界停在后一张：应按 id 先后读到两张，实际 %+v err %v", rows, err)
	}
}
