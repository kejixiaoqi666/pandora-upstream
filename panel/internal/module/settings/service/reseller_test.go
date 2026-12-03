package service

import (
	"context"
	"encoding/json"
	"testing"
)

func TestResellerSettingsDefaultsAndRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newPurchaseService(st, al)

	v, err := s.ResellerSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if v.Enabled || v.DiscountBP != 0 || v.DailyLimit != DefaultResellerDailyLimit {
		t.Fatalf("缺省值: %+v", v)
	}

	want := ResellerSettings{Enabled: true, DiscountBP: 2000, DailyLimit: 150}
	if err := s.SetResellerSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ResellerSettings(ctx); got != want {
		t.Fatalf("回读 %+v want %+v", got, want)
	}
	if len(al.entries) != 1 || al.entries[0].action != auditResellerChanged {
		t.Fatalf("应写一条审计: %+v", al.entries)
	}
	// 没变不写不审计
	if err := s.SetResellerSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("没变不该再审计: %d", len(al.entries))
	}
}

func TestResellerSettingsValidation(t *testing.T) {
	ctx := context.Background()
	s := newPurchaseService(&kvStore{kv: map[string]json.RawMessage{}}, &auditLog{})
	assertFieldValidation(t, s.SetResellerSettings(ctx, ResellerSettings{DiscountBP: -1, DailyLimit: 10}), "discount_bp")
	assertFieldValidation(t, s.SetResellerSettings(ctx, ResellerSettings{DiscountBP: ResellerDiscountBPMax + 1, DailyLimit: 10}), "discount_bp")
	assertFieldValidation(t, s.SetResellerSettings(ctx, ResellerSettings{DailyLimit: 0}), "daily_limit")
	assertFieldValidation(t, s.SetResellerSettings(ctx, ResellerSettings{DailyLimit: ResellerDailyLimitMax + 1}), "daily_limit")
}

// 库里存了越界的值：按缺省值，不让开通失败。
func TestResellerSettingsInvalidStoredFallsBack(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{
		keyResellerDiscountBP: json.RawMessage(`10000`),
		keyResellerDailyLimit: json.RawMessage(`"x"`),
	}}
	v, err := newPurchaseService(st, &auditLog{}).ResellerSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v.DiscountBP != 0 || v.DailyLimit != DefaultResellerDailyLimit {
		t.Fatalf("越界值应按缺省: %+v", v)
	}
}
