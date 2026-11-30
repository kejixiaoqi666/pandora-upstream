package service

import (
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/subscription/render"
)

func TestHostRewritesForPicksFormatAndFirstWins(t *testing.T) {
	rules := []settingssvc.HostRewrite{
		{Find: "1.2.3.4", Replace: "v6.example.com", Formats: []string{"surge", "quantumultx"}, Enabled: true},
		{Find: "1.2.3.4", Replace: "later.example.com", Formats: []string{"surge"}, Enabled: true},
		{Find: "off.example.com", Replace: "x.example.com", Formats: []string{"surge"}, Enabled: false},
		{Find: "clash-only.example.com", Replace: "y.example.com", Formats: []string{"clash"}, Enabled: true},
	}
	got := hostRewritesFor(render.FormatSurge, rules)
	if len(got) != 1 || got["1.2.3.4"] != "v6.example.com" {
		t.Fatalf("surge: %v", got)
	}
	if hostRewritesFor(render.FormatURI, rules) != nil {
		t.Fatal("没有命中的格式应为 nil")
	}
}

func TestHostRewriteFormatsMatchRender(t *testing.T) {
	all := []render.Format{
		render.FormatClash, render.FormatClashPremium, render.FormatStash, render.FormatSingbox, render.FormatURI,
		render.FormatShadowrocket, render.FormatLoon, render.FormatSurfboard, render.FormatSIP008, render.FormatSurge, render.FormatQuantumultX,
	}
	set := map[string]bool{}
	for _, f := range settingssvc.HostRewriteFormats {
		set[f] = true
	}
	if len(set) != len(all) {
		t.Fatalf("格式数不一致: %d vs %d", len(set), len(all))
	}
	for _, f := range all {
		if !set[string(f)] {
			t.Fatalf("settings 缺格式 %s", f)
		}
	}
}
