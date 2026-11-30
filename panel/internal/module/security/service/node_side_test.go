package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestEvalNode(t *testing.T) {
	if hits := evalNode(NodeRuleFact{}); len(hits) != 0 {
		t.Fatalf("没有事实不该命中：%+v", hits)
	}
	hits := evalNode(NodeRuleFact{DeviceDays: 2, MaxDevices: 12, SharedWith: 3, ScannerEvents: 5, ScannerScenarios: []int{11}})
	got := map[string]int{}
	for _, h := range hits {
		got[h.Code] = h.Score
	}
	want := map[string]int{RuleNodeMultiDevice: 20, RuleNodeSharedDevice: 10, RuleNodeScannerLink: 30}
	if len(got) != len(want) {
		t.Fatalf("三条都该命中：%+v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s 分值 %d，要 %d", k, got[k], v)
		}
	}
	// 三条加起来 60 分、3 条规则，但都不是强证据：进「观察」，不会到「本应拉黑」
	if j := judge(hits); j.Verdict != VerdictWatch || j.Strong {
		t.Fatalf("节点类规则只能到观察：%+v", j)
	}
	for _, c := range []string{RuleNodeMultiDevice, RuleNodeSharedDevice, RuleNodeScannerLink} {
		if d, ok := RuleDefOf(c); !ok || d.Family != "节点" || d.Strong {
			t.Fatalf("规则目录里 %s：%+v", c, d)
		}
	}
}

type fakeNodeSide struct {
	src     []NodeSourceFacts
	holders []NodeHolder
	usage   NodeUsage
}

func (f fakeNodeSide) SourceFacts(context.Context, []string) ([]NodeSourceFacts, error) {
	return f.src, nil
}
func (f fakeNodeSide) Holders(context.Context, string, int) ([]NodeHolder, error) {
	return f.holders, nil
}
func (f fakeNodeSide) Usage(context.Context, uuid.UUID, int) (NodeUsage, error) { return f.usage, nil }
func (f fakeNodeSide) RuleFacts(context.Context) (map[uuid.UUID]NodeRuleFact, error) {
	return nil, nil
}

func TestNodeUsageOfFlagsOnlySourcesWithRecords(t *testing.T) {
	now := time.Now()
	s := &Service{}
	if s.nodeUsageOf(context.Background(), uuid.New(), nil) != nil || s.nodeIPOf(context.Background(), "203.0.113.1") != nil {
		t.Fatal("没装配节点侧端口时应为 nil")
	}
	s.UseNodeSide(fakeNodeSide{
		src: []NodeSourceFacts{
			{IP: "203.0.113.1", Events: 0},
			{IP: "203.0.113.2", Events: 4, LastSeen: &now},
			{IP: "203.0.113.3", Blocked: true, Level: 4},
			{IP: "203.0.113.4", Events: 9},
		},
		usage: NodeUsage{Days: []NodeUsageDay{{Day: "2026-11-01", Devices: 2, Nodes: 1}}},
	})
	u := s.nodeUsageOf(context.Background(), uuid.New(), []string{"203.0.113.1", "203.0.113.2", "203.0.113.3", "203.0.113.4"})
	if u == nil || len(u.Days) != 1 {
		t.Fatalf("使用：%+v", u)
	}
	// 没事件也没规则的不列；被封的在前，其余按事件数从多到少
	if len(u.Flagged) != 3 || u.Flagged[0].IP != "203.0.113.3" || u.Flagged[1].IP != "203.0.113.4" || u.Flagged[2].IP != "203.0.113.2" {
		t.Fatalf("标记来源顺序：%+v", u.Flagged)
	}
}
