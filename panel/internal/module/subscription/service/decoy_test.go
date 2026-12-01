package service

import (
	"context"
	"strings"
	"testing"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

type decoySite struct{}

func (decoySite) Site(context.Context) (settingssvc.Site, error) {
	return settingssvc.Site{Name: "示例站", Timezone: "UTC"}, nil
}
func (decoySite) SwitchEnabled(context.Context, string) (bool, error) { return true, nil }

// 假订阅与真订阅同形：站点开着分流组时，假订阅的 Clash 里也有这些组；关着时两边都没有。
func TestDecoyCarriesRuleGroups(t *testing.T) {
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	ctx := reqmeta.With(context.Background(), reqmeta.Meta{UserAgent: "clash.meta"})
	render := func(t *testing.T, groups []settingssvc.SubscriptionRuleGroup) string {
		t.Helper()
		s := &Service{
			settings: decoySite{},
			now:      func() time.Time { return at },
			delivery: &Delivery{Extras: &fakeExtrasSettings{ruleGroups: groups}},
		}
		// 订阅域名分组不参与假订阅：预先放一份新鲜快照，免得去读库
		s.extras.snap.Store(&extrasSnapshot{ruleGroups: renderRuleGroups(groups), loadedAt: s.clock()})
		res, err := s.Decoy(ctx, DecoyRequest{Target: "clash"})
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Body)
	}
	on := settingssvc.DefaultSubscriptionRuleGroups()
	for i := range on {
		on[i].Enabled = true
	}
	if body := render(t, on); !strings.Contains(body, "name: Claude") {
		t.Fatalf("开着分流组时假订阅应带 Claude 组：\n%s", body)
	}
	if body := render(t, settingssvc.DefaultSubscriptionRuleGroups()); strings.Contains(body, "name: Claude") {
		t.Fatal("分流组关着时假订阅不该带 Claude 组")
	}
}
