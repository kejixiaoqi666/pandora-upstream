package service

// 流量加油包档位（plan_boosts）：整体替换、乐观锁、校验、只有订阅套餐能配。

import (
	"testing"

	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func dyuan(s string) decimal.Decimal { return decimal.RequireFromString(s) }

// TestUpdateBoosts 整体替换档位：写入、读回（按流量从小到大）、再替换、清空；每次 row_version 加一。
func TestUpdateBoosts(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	plan, err := e.svc.CreatePlan(ctx, monthResetCreate("加油包套餐", ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Boosts) != 0 {
		t.Fatalf("新套餐不该有档位：%+v", plan.Boosts)
	}

	d, err := e.svc.UpdateBoosts(ctx, plan.ID, BoostsUpdate{
		ExpectedRowVersion: plan.RowVersion,
		Boosts:             []Boost{{TrafficBytes: 50 << 30, Price: dyuan("20")}, {TrafficBytes: 10 << 30, Price: dyuan("5.50")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.RowVersion != plan.RowVersion+1 || len(d.Boosts) != 2 || d.Boosts[0].TrafficBytes != 10<<30 || !d.Boosts[0].Price.Equal(dyuan("5.5")) {
		t.Fatalf("写入后 %+v（row_version %d）", d.Boosts, d.RowVersion)
	}

	// 旧的 row_version 再写：冲突，档位不变
	if _, err = e.svc.UpdateBoosts(ctx, plan.ID, BoostsUpdate{ExpectedRowVersion: plan.RowVersion}); err == nil {
		t.Fatal("旧 row_version 应冲突")
	}

	d2, err := e.svc.UpdateBoosts(ctx, plan.ID, BoostsUpdate{
		ExpectedRowVersion: d.RowVersion,
		Boosts:             []Boost{{TrafficBytes: 100 << 30, Price: dyuan("30")}},
	})
	if err != nil || len(d2.Boosts) != 1 || d2.Boosts[0].TrafficBytes != 100<<30 {
		t.Fatalf("替换后 %+v %v", d2.Boosts, err)
	}
	d3, err := e.svc.UpdateBoosts(ctx, plan.ID, BoostsUpdate{ExpectedRowVersion: d2.RowVersion})
	if err != nil || len(d3.Boosts) != 0 {
		t.Fatalf("清空后 %+v %v", d3.Boosts, err)
	}
}

// TestUpdateBoostsValidation 流量越界、重复、价格为 0 或三位小数、超过 6 档都 422；一次性套餐不能配。
func TestUpdateBoostsValidation(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	plan, err := e.svc.CreatePlan(ctx, monthResetCreate("校验套餐", ""))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]Boost{
		"boosts.0.traffic_bytes": {{TrafficBytes: 1 << 20, Price: dyuan("5")}},
		"boosts.1.price":         {{TrafficBytes: 10 << 30, Price: dyuan("5")}, {TrafficBytes: 20 << 30, Price: dyuan("0")}},
		"boosts.0.price":         {{TrafficBytes: 10 << 30, Price: dyuan("5.123")}},
	}
	for key, bs := range cases {
		_, err := e.svc.UpdateBoosts(ctx, plan.ID, BoostsUpdate{ExpectedRowVersion: plan.RowVersion, Boosts: bs})
		if errCode(err) != errs.ValidationFailed || errFields(err)[key] == "" {
			t.Fatalf("%s：应 422 并标出该字段，得到 %v", key, err)
		}
	}
	dup := []Boost{{TrafficBytes: 10 << 30, Price: dyuan("5")}, {TrafficBytes: 10 << 30, Price: dyuan("6")}}
	if _, err := e.svc.UpdateBoosts(ctx, plan.ID, BoostsUpdate{ExpectedRowVersion: plan.RowVersion, Boosts: dup}); errFields(err)["boosts.1.traffic_bytes"] == "" {
		t.Fatalf("重复档位应标出，得到 %v", err)
	}
	var seven []Boost
	for i := int64(1); i <= 7; i++ {
		seven = append(seven, Boost{TrafficBytes: i << 30, Price: dyuan("1")})
	}
	if _, err := e.svc.UpdateBoosts(ctx, plan.ID, BoostsUpdate{ExpectedRowVersion: plan.RowVersion, Boosts: seven}); errFields(err)["boosts"] == "" {
		t.Fatalf("超过 6 档应拒，得到 %v", err)
	}

	one, err := e.svc.CreatePlan(ctx, PlanCreate{
		Kind: KindOneTime, Name: "一次性不能配", OneTime: &OneTimeInput{UnitAmount: dyuan("10")},
		Usage: UsageInput{TrafficBytes: int64Ptr(100 << 30)},
		Sales: SalesInput{Visibility: VisibilityPublic, AllowNewPurchase: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.UpdateBoosts(ctx, one.ID, BoostsUpdate{ExpectedRowVersion: one.RowVersion, Boosts: []Boost{{TrafficBytes: 10 << 30, Price: dyuan("5")}}})
	if errFields(err)["boosts"] == "" {
		t.Fatalf("一次性套餐应拒，得到 %v", err)
	}
}
