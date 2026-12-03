package service

import (
	"testing"
)

// 真库往返：缺行读缺省（两组关着），整份保存后读回规整后的值，jsonb 往返不丢顺序与空数组。
func TestRuleGroupsRoundTripPG(t *testing.T) {
	svc, r, ctx, al := newPG(t)
	if err := r.Delete(ctx, keySubscriptionRuleGroups); err != nil {
		t.Fatal(err)
	}
	gs, err := svc.SubscriptionRuleGroups(ctx)
	if err != nil || len(gs) != 2 || gs[0].Enabled || gs[1].Enabled {
		t.Fatalf("缺行应是两组关着的预置：%+v %v", gs, err)
	}
	gs[0].Enabled = true
	gs = append(gs, SubscriptionRuleGroup{Name: "视频", Enabled: true, Rules: []string{"DOMAIN-SUFFIX,Video.Example"}})
	if err := svc.SetSubscriptionRuleGroups(ctx, gs); err != nil {
		t.Fatal(err)
	}
	got, err := svc.SubscriptionRuleGroups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !got[0].Enabled || got[1].Enabled || got[2].Name != "视频" || got[2].Rules[0] != "DOMAIN-SUFFIX,video.example" ||
		got[2].ExcludeCountries == nil || len(got[2].ExcludeCountries) != 0 {
		t.Fatalf("读回：%+v", got)
	}
	if len(al.entries) != 1 {
		t.Fatalf("审计 %d 条", len(al.entries))
	}
}
