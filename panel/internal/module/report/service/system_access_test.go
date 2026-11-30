package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeAccessHealth struct {
	stale, lossy []string
	err          error
}

func (f fakeAccessHealth) AccessIssues(context.Context) ([]string, []string, error) {
	return f.stale, f.lossy, f.err
}

// 节点访问留证一项：没接入为 unknown；读失败为 unknown；没问题为 ok；有问题为 warn 且消息带服务器名，永远不是 down。
func TestAccessComponent(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		access   AccessHealth
		state    string
		contains []string
	}{
		{"未接入", nil, StateUnknown, nil},
		{"读失败", fakeAccessHealth{err: errors.New("x")}, StateUnknown, nil},
		{"正常", fakeAccessHealth{}, StateOK, nil},
		{"久未上报", fakeAccessHealth{stale: []string{"甲机", "乙机"}}, StateWarn, []string{"很久没上报", "甲机", "乙机"}},
		{"记不全", fakeAccessHealth{lossy: []string{"丙机"}}, StateWarn, []string{"记不全", "丙机"}},
	}
	for _, c := range cases {
		s := &Service{deps: Deps{Access: c.access}}
		got := s.accessComponent(ctx)
		if got.Key != "node_access" || got.State != c.state {
			t.Fatalf("%s: key=%q state=%q want %q", c.name, got.Key, got.State, c.state)
		}
		for _, w := range c.contains {
			if !strings.Contains(got.Message, w) {
				t.Fatalf("%s: 消息 %q 缺 %q", c.name, got.Message, w)
			}
		}
	}
	both := (&Service{deps: Deps{Access: fakeAccessHealth{stale: []string{"甲"}, lossy: []string{"乙"}}}}).accessComponent(ctx)
	if both.Metrics["stale"] != 1 || both.Metrics["lossy"] != 1 {
		t.Fatalf("metrics=%v", both.Metrics)
	}
}
