package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// 回包形状照 catalog 的 createPlanResponse：价格按周期对上（回包顺序可以不同），版本取已发布的那个。
func TestCatalogPlanFrom(t *testing.T) {
	spec := perfActivatePlans[1] // 月付 + 年付，不限量
	raw := `{"plan":{"id":"p1","code":"plan-auto","prices":[
		{"id":"y","billing_interval":"year","interval_count":1},
		{"id":"m","billing_interval":"month","interval_count":1}],
		"versions":[{"id":"v0","status":"draft"},{"id":"v1","status":"published"}]}}`
	var out planCreateResponse
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	cp, err := catalogPlanFrom(spec, out)
	if err != nil {
		t.Fatal(err)
	}
	if cp.PlanID != "p1" || cp.Code != "plan-auto" || cp.VersionID != "v1" || cp.TrafficGB != 0 {
		t.Fatalf("套餐字段不对：%+v", cp)
	}
	if len(cp.Prices) != 2 || cp.Prices[0].PriceID != "m" || cp.Prices[1].PriceID != "y" || cp.Prices[1].UnitAmountCents != 30000 {
		t.Fatalf("价格没按周期对上：%+v", cp.Prices)
	}

	noPub := out
	noPub.Plan.Versions = noPub.Plan.Versions[:1]
	if _, err := catalogPlanFrom(spec, noPub); err == nil || !strings.Contains(err.Error(), "已发布") {
		t.Fatalf("没有已发布版本应报错：%v", err)
	}
	noYear := out
	noYear.Plan.Prices = noYear.Plan.Prices[1:]
	if _, err := catalogPlanFrom(spec, noYear); err == nil || !strings.Contains(err.Error(), "year×1") {
		t.Fatalf("缺一档价格应报错：%v", err)
	}
}
