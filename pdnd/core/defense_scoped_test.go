package core

import (
	"testing"
	"time"
)

type drainCore struct {
	Core
	consumers []string
	win       DefenseWindow
}

func (d *drainCore) DrainDefenseWindow(consumer string, _ time.Time) DefenseWindow {
	d.consumers = append(d.consumers, consumer)
	return d.win
}

// 多面板共用内核时，每个面板只拿到自己入站的桶，入站标签还原成面板自己的名字；
// 没有入站标签的桶（监听层失败）保留；取数方名带面板前缀，互不抢。
func TestScopedDefenseWindowFiltersByPanel(t *testing.T) {
	a := NewScopedCore(nil, TagScopePrefix("panel-a"))
	b := NewScopedCore(nil, TagScopePrefix("panel-b"))
	inner := &drainCore{win: DefenseWindow{Buckets: []DefenseBucket{
		{Source: "203.0.113.1", Scenario: 6, Count: 1, Inbound: a.scoped("node-a")},
		{Source: "203.0.113.2", Scenario: 6, Count: 1, Inbound: b.scoped("node-b")},
		{Source: "203.0.113.3", Scenario: 2, Count: 1, Inbound: ""},
	}, Stats: DefenseStats{Mode: "enforce"}}}
	a.inner, b.inner = inner, inner

	wa := a.DrainDefenseWindow("x", time.Unix(1, 0))
	if len(wa.Buckets) != 2 || wa.Buckets[0].Inbound != "node-a" || wa.Buckets[1].Inbound != "" {
		t.Fatalf("面板 a 应只拿到自己的入站和无标签的桶：%+v", wa.Buckets)
	}
	inner.win.Buckets = []DefenseBucket{
		{Source: "203.0.113.1", Inbound: a.scoped("node-a")},
		{Source: "203.0.113.2", Inbound: b.scoped("node-b")},
	}
	wb := b.DrainDefenseWindow("x", time.Unix(1, 0))
	if len(wb.Buckets) != 1 || wb.Buckets[0].Inbound != "node-b" {
		t.Fatalf("面板 b 应只拿到自己的入站：%+v", wb.Buckets)
	}
	if wb.Stats.Mode != "enforce" || wa.Stats.Mode != "enforce" {
		t.Fatalf("统计原样带出：%+v %+v", wa.Stats, wb.Stats)
	}
	if len(inner.consumers) != 2 || inner.consumers[0] == inner.consumers[1] {
		t.Fatalf("两个面板的取数方名必须不同：%v", inner.consumers)
	}
}

// 内核没有防御层时，取数返回空窗口而不是崩。
func TestScopedDefenseWindowWithoutDefenseKernel(t *testing.T) {
	s := NewScopedCore(&nopCore{}, "p/")
	now := time.Unix(5, 0)
	if w := s.DrainDefenseWindow("x", now); len(w.Buckets) != 0 || !w.End.Equal(now) {
		t.Fatalf("应返回空窗口：%+v", w)
	}
}

type nopCore struct{ Core }
