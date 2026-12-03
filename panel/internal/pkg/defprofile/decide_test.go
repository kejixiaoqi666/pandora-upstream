package defprofile

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

func cand(band Band, kind ipintel.Kind, strikes int) Candidate {
	return Candidate{Result: Result{Band: band}, Kind: kind, PriorStrikes: strikes}
}

func TestDecideOnlySevereIsActedOn(t *testing.T) {
	for _, b := range []Band{BandLow, BandWatch, BandElevated, BandHigh} {
		if d := Decide(cand(b, ipintel.KindDatacenter, 0)); d.Action != ActionNone || d.Why != WhyBelowBand {
			t.Errorf("%s 不该处置：%+v", b, d)
		}
	}
	if d := Decide(cand(BandSevere, ipintel.KindDatacenter, 0)); d.Action != ActionBlock || d.Level != 4 {
		t.Fatalf("%+v", d)
	}
}

// 共享出口类网络和私有地址永远不自动处置，哪怕评分最高。
func TestDecideSkipsSharedExitsAndPrivate(t *testing.T) {
	for _, k := range []ipintel.Kind{ipintel.KindISP, ipintel.KindMobile, ipintel.KindEducation} {
		for _, strikes := range []int{0, 2, 9} {
			if d := Decide(cand(BandSevere, k, strikes)); d.Action != ActionNone || d.Why != WhySharedExit {
				t.Errorf("%s/%d 不该自动处置：%+v", k, strikes, d)
			}
		}
	}
	if d := Decide(cand(BandSevere, ipintel.KindPrivate, 0)); d.Action != ActionNone || d.Why != WhyPrivate {
		t.Fatalf("%+v", d)
	}
	for _, k := range []ipintel.Kind{ipintel.KindDatacenter, ipintel.KindScanner, ipintel.KindUnknown} {
		if d := Decide(cand(BandSevere, k, 0)); d.Action != ActionBlock {
			t.Errorf("%s 应处置：%+v", k, d)
		}
	}
}

func TestDecideTTLEscalatesThenProposes(t *testing.T) {
	want := []struct {
		strikes int
		ttl     time.Duration
		after   int
		propose bool
	}{
		{0, 10 * time.Minute, 1, false},
		{1, time.Hour, 2, false},
		{2, 24 * time.Hour, 3, false},
		{3, 24 * time.Hour, 4, true},
		{8, 24 * time.Hour, 9, true},
		{-5, 10 * time.Minute, 1, false}, // 脏数据当作没有记录
	}
	for _, w := range want {
		d := Decide(cand(BandSevere, ipintel.KindDatacenter, w.strikes))
		if d.Action != ActionBlock || d.Level != 4 || d.TTL != w.ttl || d.Strikes != w.after || d.Propose != w.propose {
			t.Errorf("strikes=%d：%+v，应为 %+v", w.strikes, d, w)
		}
	}
}

// 自动处置绝不超过 L4 的有效期上限（24 小时）；L5 只是提议。
func TestDecideNeverAutoCreatesLongBan(t *testing.T) {
	for strikes := 0; strikes < 50; strikes++ {
		d := Decide(cand(BandSevere, ipintel.KindUnknown, strikes))
		if d.Action != ActionBlock || d.Level != 4 || d.TTL > 24*time.Hour {
			t.Fatalf("strikes=%d 自动处置越界：%+v", strikes, d)
		}
	}
}
