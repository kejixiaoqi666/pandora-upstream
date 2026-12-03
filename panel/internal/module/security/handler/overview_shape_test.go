package handler

import (
	"encoding/json"
	"sort"
	"testing"

	"github.com/aegispanel/aegis/internal/module/security/service"
)

// 防御总览的合计与趋势必须带齐每一种处置结果：前端 zod 约定把它们全列为必填，缺一个整页「读取失败」
// （11-03 加 challenged 时漏了这里，订阅防御页打不开）。加新的处置结果时这条测试会提醒同改。
func TestOverviewShapeCoversEveryVerdict(t *testing.T) {
	want := []string{"pass", service.VerdictWouldBlock, service.VerdictBlocked, service.VerdictObserve,
		service.VerdictWouldHoneypot, service.VerdictHoneypot, service.VerdictChallenged}
	sort.Strings(want)
	for name, v := range map[string]any{"totals": totalsDTO{}, "trend": trendDTO{}} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		delete(m, "hour")
		got := make([]string, 0, len(m))
		for k := range m {
			got = append(got, k)
		}
		sort.Strings(got)
		if len(got) != len(want) {
			t.Fatalf("%s 的键 %v，应为 %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s 的键 %v，应为 %v", name, got, want)
			}
		}
	}
}
