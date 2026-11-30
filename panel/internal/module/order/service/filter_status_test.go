package service

import (
	"errors"
	"slices"
	"testing"
)

// 列表筛选只认库里的 5 态；draft、processing、refunded 这类库里没有的状态回 ErrUnknownStatus。
func TestNormalizeStatuses(t *testing.T) {
	got, err := normalizeStatuses([]string{" paid ", "fulfilled", "paid", "", "expired"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"paid", "fulfilled", "expired"}; !slices.Equal(got, want) {
		t.Fatalf("去空白、去重、保序后应为 %v，得到 %v", want, got)
	}
	for _, st := range []string{"draft", "processing", "trialing", "refunded", "partially_refunded"} {
		if _, err := normalizeStatuses([]string{"paid", st}); !errors.Is(err, ErrUnknownStatus) {
			t.Fatalf("%s 应回 ErrUnknownStatus，得到 %v", st, err)
		}
	}
	if got, err := normalizeStatuses(nil); err != nil || got != nil {
		t.Fatalf("不筛状态应为 nil、nil，得到 %v、%v", got, err)
	}
}

// 后台列表按种类筛选只认库里的 6 种；排序键只认 created、amount。
func TestNormalizeKinds(t *testing.T) {
	got, err := normalizeKinds([]string{" new ", "renewal", "new", "traffic_reset"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"new", "renewal", "traffic_reset"}; !slices.Equal(got, want) {
		t.Fatalf("应为 %v，得到 %v", want, got)
	}
	for _, k := range []string{"addon", "pack", "refund"} {
		if _, err := normalizeKinds([]string{"new", k}); !errors.Is(err, ErrUnknownKind) {
			t.Fatalf("%s 应回 ErrUnknownKind，得到 %v", k, err)
		}
	}
}
