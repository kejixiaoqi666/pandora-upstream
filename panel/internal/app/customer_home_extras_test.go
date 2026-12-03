package app

import (
	"context"
	"errors"
	"testing"

	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

type fakeRegions struct {
	out []nodesvc.RegionCount
	err error
}

func (f fakeRegions) RegionCounts(context.Context) ([]nodesvc.RegionCount, error) {
	return f.out, f.err
}

type fakeDownloads struct {
	out settingssvc.Downloads
	err error
}

func (f fakeDownloads) PublicDownloads(context.Context) (settingssvc.Downloads, error) {
	return f.out, f.err
}

func TestCustomerHomeExtras(t *testing.T) {
	ctx := context.Background()
	p := &customerHome{}
	if p.loadRegions(ctx) != nil || p.loadApps(ctx) != nil {
		t.Fatal("没装配时两节都没有")
	}

	p.useExtras(
		fakeRegions{out: []nodesvc.RegionCount{{Code: "HK", Nodes: 4}, {Code: "ZZ", Nodes: 9}, {Code: "JP", Nodes: 1}}},
		fakeDownloads{out: settingssvc.Downloads{Apps: []settingssvc.DownloadApp{
			{Platform: "windows", Name: "W", URL: "https://example.invalid/w"},
			{Platform: "ios", Name: "I", URL: "https://example.invalid/i"},
			{Platform: "android", Name: "A1", URL: "https://example.invalid/a1"},
			{Platform: "android", Name: "A2", URL: "https://example.invalid/a2"},
		}}},
	)
	regions := p.loadRegions(ctx)
	if len(regions) != 2 || regions[0].Name != "中国香港" || regions[0].Nodes != 4 || regions[1].Name != "日本" {
		t.Fatalf("地区不对（叫不出中文名的要跳过）: %+v", regions)
	}
	apps := p.loadApps(ctx)
	var got []string
	for _, a := range apps {
		got = append(got, a.Platform+":"+a.Name)
	}
	want := []string{"iPhone / iPad:I", "安卓:A1", "安卓:A2", "Windows:W"}
	if len(got) != len(want) {
		t.Fatalf("下载 = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("下载 = %v, want %v", got, want)
		}
	}

	p.useExtras(fakeRegions{err: errors.New("boom")}, fakeDownloads{err: errors.New("boom")})
	if p.loadRegions(ctx) != nil || p.loadApps(ctx) != nil {
		t.Fatal("读失败时这一节不出，不报错")
	}
}
