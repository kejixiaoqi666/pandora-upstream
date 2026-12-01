package app

import (
	"context"
	"errors"
	"testing"

	nodetask "github.com/aegispanel/aegis/internal/module/node/task"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

type fakeIPIntelNode struct {
	nodetask.Service
	intel, lists, grey, geosite int
}

func (f *fakeIPIntelNode) RefreshGeoSite(context.Context) (bool, error) {
	f.geosite++
	return true, nil
}

func (f *fakeIPIntelNode) RefreshIPIntel(context.Context) (bool, error)  { f.intel++; return true, nil }
func (f *fakeIPIntelNode) RefreshIPLists(context.Context) (int, error)   { f.lists++; return 3, nil }
func (f *fakeIPIntelNode) RefreshGreyLists(context.Context) (int, error) { f.grey++; return 1, nil }

type fakeSwitches struct {
	on    bool
	err   error
	asked []string
}

func (f *fakeSwitches) SwitchEnabled(_ context.Context, code string) (bool, error) {
	f.asked = append(f.asked, code)
	return f.on, f.err
}

// 外部 IP 情报缺省关：开关关着或读不到时，两个下载任务都不往下调（不出网）；打开后才下载。
// 管理员自己填的灰名单不归这个开关：无论开关怎样都照常拉，也不读开关。
func TestIPIntelFetchOnlyWhenSwitchIsOn(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	for _, c := range []struct {
		name    string
		sw      fakeSwitches
		fetched int
		wantErr error
	}{
		{"关着", fakeSwitches{on: false}, 0, nil},
		{"读开关出错", fakeSwitches{on: true, err: boom}, 0, boom},
		{"开着", fakeSwitches{on: true}, 1, nil},
	} {
		node, sw := &fakeIPIntelNode{}, c.sw
		g := ipIntelGate{Service: node, switches: &sw}
		changed, err1 := g.RefreshIPIntel(ctx)
		n, err2 := g.RefreshIPLists(ctx)
		if gn, err := g.RefreshGreyLists(ctx); err != nil || gn != 1 || node.grey != 1 {
			t.Errorf("%s：灰名单应照常拉，得 (%d, %v)、调了 %d 次", c.name, gn, err, node.grey)
		}
		if node.intel != c.fetched || node.lists != c.fetched {
			t.Errorf("%s：下载了 ASN %d 次、名单 %d 次，应各 %d 次", c.name, node.intel, node.lists, c.fetched)
		}
		if !errors.Is(err1, c.wantErr) || !errors.Is(err2, c.wantErr) {
			t.Errorf("%s：错误 %v / %v，要 %v", c.name, err1, err2, c.wantErr)
		}
		if c.fetched == 0 && (changed || n != 0) {
			t.Errorf("%s：没下载却报告换了数据（%v, %d）", c.name, changed, n)
		}
		for _, code := range sw.asked {
			if code != settingssvc.SwitchSecurityIPIntelFetch {
				t.Errorf("%s：读的开关是 %q", c.name, code)
			}
		}
		if len(sw.asked) != 2 {
			t.Errorf("%s：两个任务各读一次开关，实际 %d 次", c.name, len(sw.asked))
		}
	}
}

// 域名分类数据的下载归开关 node.geosite_fetch：关着或读不到开关时不往下调（不出网），开着才交给 node；不读 IP 情报的开关。
func TestGeoSiteFetchFollowsItsSwitch(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	for _, c := range []struct {
		name    string
		sw      fakeSwitches
		fetched int
		wantErr error
	}{
		{"关着", fakeSwitches{on: false}, 0, nil},
		{"读开关出错", fakeSwitches{on: true, err: boom}, 0, boom},
		{"开着", fakeSwitches{on: true}, 1, nil},
	} {
		node, sw := &fakeIPIntelNode{}, c.sw
		changed, err := ipIntelGate{Service: node, switches: &sw}.RefreshGeoSite(ctx)
		if node.geosite != c.fetched || changed != (c.fetched == 1) || !errors.Is(err, c.wantErr) {
			t.Errorf("%s：调了 %d 次、changed=%v、err=%v", c.name, node.geosite, changed, err)
		}
		if len(sw.asked) != 1 || sw.asked[0] != settingssvc.SwitchNodeGeoSiteFetch {
			t.Errorf("%s：读的开关是 %v", c.name, sw.asked)
		}
	}
}
