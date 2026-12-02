package service

import (
	"context"
	"net/netip"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

type countingClassifier struct{ n int }

func (c *countingClassifier) ClassifySource(context.Context, netip.Addr) ipintel.Class {
	c.n++
	return ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh}
}

// 同一次判定里归类只查一次，结果每次都一样。
func TestLazyClassClassifiesOnce(t *testing.T) {
	cc := &countingClassifier{}
	s := &Service{class: cc}
	lc := &lazyClass{s: s, addr: netip.MustParseAddr("192.0.2.7")}
	for i := 0; i < 3; i++ {
		if got := lc.get(context.Background()); got.Kind != ipintel.KindDatacenter {
			t.Fatalf("kind = %v", got.Kind)
		}
	}
	if cc.n != 1 {
		t.Fatalf("classify calls = %d, want 1", cc.n)
	}
}
