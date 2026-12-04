package service

import (
	"context"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// boostSwitchSite 是只有加油包开关可调的站点设置：其余开关一律开着。
type boostSwitchSite struct {
	fakeSite
	boostOn bool
}

func (s boostSwitchSite) SwitchEnabled(_ context.Context, code string) (bool, error) {
	if code == settingssvc.SwitchReleaseTrafficBoost {
		return s.boostOn, nil
	}
	return true, nil
}

// TestMySubscriptionsBoostsFollowSwitchPG：加油包开关开着时「我的套餐」带套餐配的档位，关着时 boosts 为空（不是 nil），
// 用户端三处入口按它是否为空显示，关着就不会出现点进去才被报价拒绝的死路。
func TestMySubscriptionsBoostsFollowSwitchPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	e.exec(t, ctx, `INSERT INTO plan_boosts (plan_id, traffic_bytes, price, sort) VALUES (?, ?, 5, 0), (?, ?, 20, 1)`,
		planID, 10*gib, planID, 50*gib)
	provision(t, e, ctx, user, planID, versionID, "")

	for _, tc := range []struct {
		on   bool
		want int
	}{{true, 2}, {false, 0}} {
		e.svc.settings = boostSwitchSite{boostOn: tc.on}
		mine, err := e.svc.MySubscriptions(userCtx(ctx, user))
		if err != nil {
			t.Fatal(err)
		}
		if len(mine.Subscriptions) != 1 {
			t.Fatalf("订阅数 %d", len(mine.Subscriptions))
		}
		bs := mine.Subscriptions[0].Boosts
		if bs == nil || len(bs) != tc.want {
			t.Fatalf("开关 %v：boosts %+v，应有 %d 档且不为 nil", tc.on, bs, tc.want)
		}
		if tc.on && (bs[0].TrafficBytes != 10*gib || bs[1].TrafficBytes != 50*gib) {
			t.Fatalf("开关开着时档位 %+v", bs)
		}
	}
}
