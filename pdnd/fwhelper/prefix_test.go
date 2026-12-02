package fwhelper

import (
	"math/rand"
	"net/netip"
	"testing"
	"time"
)

// 小地址空间里逐个地址核对：10.0.0.0/22（1024 个地址）与 2001:db8::/118（1024 个地址）。
func universe(v6 bool) []netip.Addr {
	var out []netip.Addr
	if v6 {
		base := netip.MustParseAddr("2001:db8::").As16()
		for i := 0; i < 1024; i++ {
			b := base
			b[14], b[15] = byte(i>>8), byte(i)
			out = append(out, netip.AddrFrom16(b))
		}
		return out
	}
	for i := 0; i < 1024; i++ {
		out = append(out, netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}))
	}
	return out
}

func randPrefix(rng *rand.Rand, v6 bool) netip.Prefix {
	addrs := universe(v6)
	a := addrs[rng.Intn(len(addrs))]
	lo, hi := 22, 32
	if v6 {
		lo, hi = 118, 128
	}
	// 偶尔给个更宽的前缀，包住整个小空间
	bits := lo + rng.Intn(hi-lo+1)
	if rng.Intn(10) == 0 {
		bits = lo - 1 - rng.Intn(3)
	}
	return netip.PrefixFrom(a, bits).Masked()
}

func TestDisjointDenyMatchesBruteForce(t *testing.T) {
	for _, v6 := range []bool{false, true} {
		rng := rand.New(rand.NewSource(7))
		for round := 0; round < 300; round++ {
			var in []DenyElem
			for i, n := 0, 1+rng.Intn(12); i < n; i++ {
				in = append(in, DenyElem{Prefix: randPrefix(rng, v6), TTL: time.Duration(1+rng.Intn(5)) * time.Minute})
			}
			out, err := disjointDeny(in)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range universe(v6) {
				var want time.Duration
				for _, e := range in {
					if e.Prefix.Contains(a) && e.TTL > want {
						want = e.TTL
					}
				}
				var got time.Duration
				hits := 0
				for _, e := range out {
					if e.Prefix.Contains(a) {
						got, hits = e.TTL, hits+1
					}
				}
				if got != want || hits > 1 {
					t.Fatalf("v6=%v 轮 %d 地址 %s：期望有效期 %v，得到 %v（命中 %d 个元素）\n输入 %v\n输出 %v", v6, round, a, want, got, hits, in, out)
				}
			}
		}
	}
}

func TestMergePrefixesIsUnionAndDisjoint(t *testing.T) {
	for _, v6 := range []bool{false, true} {
		rng := rand.New(rand.NewSource(11))
		for round := 0; round < 300; round++ {
			var in []netip.Prefix
			for i, n := 0, 1+rng.Intn(10); i < n; i++ {
				in = append(in, randPrefix(rng, v6))
			}
			out := mergePrefixes(in)
			for _, a := range universe(v6) {
				want := false
				for _, p := range in {
					want = want || p.Contains(a)
				}
				hits := 0
				for _, p := range out {
					if p.Contains(a) {
						hits++
					}
				}
				if (hits > 0) != want || hits > 1 {
					t.Fatalf("v6=%v 地址 %s：期望命中=%v，输出里命中 %d 个\n输入 %v\n输出 %v", v6, a, want, hits, in, out)
				}
			}
		}
	}
}

func TestDisjointDenySplitShape(t *testing.T) {
	out, err := disjointDeny([]DenyElem{
		{Prefix: netip.MustParsePrefix("198.51.100.0/24"), TTL: time.Minute},
		{Prefix: netip.MustParsePrefix("198.51.100.77/32"), TTL: time.Hour},
	})
	if err != nil {
		t.Fatal(err)
	}
	// /24 去掉一个 /32 要拆成 8 段（/25 到 /32 各一段），加上 /32 自己共 9 个元素
	if len(out) != 9 {
		t.Fatalf("应有 9 个元素：%v", out)
	}
	for _, e := range out {
		want := time.Minute
		if e.Prefix.Bits() == 32 && e.Prefix.Addr().String() == "198.51.100.77" {
			want = time.Hour
		}
		if e.TTL != want {
			t.Errorf("%s 的有效期应为 %v，得到 %v", e.Prefix, want, e.TTL)
		}
	}
}

func TestDisjointDenyEqualPrefixTakesLongerTTL(t *testing.T) {
	p := netip.MustParsePrefix("203.0.113.0/24")
	out, err := disjointDeny([]DenyElem{{Prefix: p, TTL: time.Minute}, {Prefix: p, TTL: time.Hour}, {Prefix: p, TTL: time.Second}})
	if err != nil || len(out) != 1 || out[0].TTL != time.Hour {
		t.Fatalf("同一前缀取最长有效期：%v %v", out, err)
	}
}

func TestDisjointDenyElementCap(t *testing.T) {
	var in []DenyElem
	// 每个 /8 里放很多更长有效期的 /32，拆出的段会超过上限
	in = append(in, DenyElem{Prefix: netip.MustParsePrefix("10.0.0.0/8"), TTL: time.Minute})
	for i := 0; i < 60000; i++ {
		in = append(in, DenyElem{Prefix: netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(i >> 8), byte(i), 1}), 32), TTL: time.Hour})
	}
	if _, err := disjointDeny(in); err == nil {
		t.Fatal("拆出的段太多应拒绝")
	}
}

func TestFlipBit(t *testing.T) {
	if got := flipBit(netip.MustParseAddr("10.0.0.0"), 0); got.String() != "138.0.0.0" {
		t.Errorf("IPv4 第 0 位：%s", got)
	}
	if got := flipBit(netip.MustParseAddr("10.0.0.0"), 31); got.String() != "10.0.0.1" {
		t.Errorf("IPv4 第 31 位：%s", got)
	}
	if got := flipBit(netip.MustParseAddr("2001:db8::"), 127); got.String() != "2001:db8::1" {
		t.Errorf("IPv6 第 127 位：%s", got)
	}
	if got := flipBit(netip.MustParseAddr("2001:db8::"), 8); got.String() != "2081:db8::" {
		t.Errorf("IPv6 第 8 位（第二个字节的最高位）：%s", got)
	}
}
