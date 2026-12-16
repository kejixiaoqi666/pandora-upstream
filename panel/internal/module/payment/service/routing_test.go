package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/payment/repo"
	"github.com/google/uuid"
)

func TestRoutingWeightedTickets(t *testing.T) {
	r := routeTracker{evidence: []repo.RouteEvidence{
		{Code: "a", Method: "pay", Samples: 4},
		{Code: "b", Method: "pay", Samples: 4, Successes: 4},
		{Code: "c", Method: "pay", Samples: 1},
	}}
	m := r.snapshot(time.Now())
	counts := map[string]int{}
	for ticket := range 150 {
		ps := []PaymentMethod{{Provider: "a", Method: "pay"}, {Provider: "b", Method: "other"}, {Provider: "b", Method: "pay"}, {Provider: "c", Method: "pay"}}
		m.rank(ps, []int{0, 2, 3}, nil, func(total int) int {
			if total != 150 {
				t.Fatalf("总权重=%d", total)
			}
			return ticket
		})
		counts[ps[0].Provider]++
		if ps[1].Method != "other" || (ticket >= 100 && (ps[2].Provider != "a" || ps[3].Provider != "b")) {
			t.Fatalf("顺序=%v", ps)
		}
	}
	if counts["a"] != 25 || counts["b"] != 75 || counts["c"] != 50 {
		t.Fatal(counts)
	}
}

func TestRoutingCooldown(t *testing.T) {
	now := time.Now()
	s := Service{now: func() time.Time { return now }}
	s.routing.nextRefresh = now.Add(time.Hour)
	k := routeKey{"a", "pay"}
	check := func(state string, weight int) {
		t.Helper()
		m := s.routeSnapshot(t.Context())
		if h := m.health(k); h.State != state || h.Weight != weight || (state != "healthy" && h.LastIssueAt == nil) {
			t.Fatalf("期望 %s，实际 %+v", state, h)
		}
		if m.health(routeKey{"a", "other"}).Weight != 50 {
			t.Fatal("波及其他方式")
		}
	}
	u := uuid.New()
	for range 8 {
		s.noteRouteFailure("a", "pay", u)
	}
	check("degraded", 25)
	s.noteRouteFailure("a", "pay", uuid.New())
	check("paused", 0)
	list := func() []PaymentMethod {
		return s.routeMethods(t.Context(), []PaymentMethod{{Provider: "a", Method: "pay"}, {Provider: "x"}, {Provider: "b", Method: "pay"}, {Provider: "y"}}, nil)
	}
	if got := list(); len(got) != 3 || got[0].Provider != "b" || got[1].Provider != "x" || got[2].Provider != "y" {
		t.Fatal(got)
	}
	for range 2 {
		s.noteRouteFailure("b", "pay", uuid.New())
	}
	if got := list(); len(got) != 4 || got[0].Provider != "a" || got[2].Provider != "b" {
		t.Fatal(got)
	}
	now = now.Add(2 * time.Minute)
	check("recovering", 2)
	now = now.Add(8 * time.Minute)
	check("healthy", 50)
}
