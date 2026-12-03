package service

import (
	"slices"
	"testing"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

func TestCountRegions(t *testing.T) {
	code := func(s string) *string { return &s }
	rows := []repo.NodeCountry{
		{CountryCode: code("hk"), Name: "香港01"},
		{CountryCode: code("HK"), Name: "香港02"},
		{Name: "🇯🇵日本01"},                        // 没填国家代码，取名字开头的国旗
		{CountryCode: code(""), Name: " 🇸🇬新加坡"}, // 空串同没填
		{CountryCode: code("CN"), Name: "境内入口"}, // 境内不算
		{Name: "🇨🇳境内"},
		{Name: "测试节点"},    // 都没有，不算
		{Name: "🇭日本半个国旗"}, // 只有一个区域指示符，不算
		{CountryCode: code("JP"), Name: "日本02"},
		{CountryCode: code("JPN"), Name: "三位代码"},
	}
	got := countRegions(rows)
	want := []RegionCount{{Code: "HK", Nodes: 2}, {Code: "JP", Nodes: 2}, {Code: "SG", Nodes: 1}}
	if !slices.Equal(got, want) {
		t.Fatalf("countRegions = %v, want %v", got, want)
	}
	if len(countRegions(nil)) != 0 {
		t.Fatal("空输入应得空结果")
	}
}

func TestFlagCode(t *testing.T) {
	for name, want := range map[string]string{
		"🇺🇸美国":   "US",
		"🇬🇧":     "GB",
		"美国🇺🇸":   "",
		"":       "",
		"🇺":      "",
		"🇺x美国":   "",
		"  🇩🇪德国": "DE",
	} {
		if got := flagCode(name); got != want {
			t.Errorf("flagCode(%q) = %q, want %q", name, got, want)
		}
	}
}
