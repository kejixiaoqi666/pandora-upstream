package defrules

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math/rand"
	"net/netip"
	"runtime"
	"strings"
	"testing"
	"time"
)

var (
	t0   = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	pfx  = netip.MustParsePrefix
	addr = netip.MustParseAddr
)

func deny(id uint64, p string, level uint8, ttl time.Duration) Rule {
	return Rule{Op: Deny, Level: level, Prefix: pfx(p), TTL: ttl, ID: id, Reason: 7}
}

func snapshot(seq uint64, rules ...Rule) Bundle {
	return Bundle{Kind: Snapshot, Seq: seq, Issued: t0, Rules: rules}
}

func mustEncode(t *testing.T, b Bundle) []byte {
	t.Helper()
	raw, err := Encode(b)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestRoundTrip(t *testing.T) {
	b := Bundle{Kind: Delta, Seq: 9, BaseSeq: 8, Issued: t0, Rules: []Rule{
		deny(1, "203.0.113.0/24", LevelTemp, time.Hour),
		deny(2, "2001:db8:1:2::/64", LevelLong, 30*24*time.Hour),
		deny(3, "10.0.0.0/8", LevelTemp, time.Minute),
		{Op: Remove, ID: 99},
	}}
	got, err := Decode(mustEncode(t, b))
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != Delta || got.Seq != 9 || got.BaseSeq != 8 || !got.Issued.Equal(t0) || len(got.Rules) != 4 {
		t.Fatalf("头不对：%+v", got)
	}
	for i := range b.Rules {
		if got.Rules[i] != b.Rules[i] {
			t.Fatalf("第 %d 条：%+v ≠ %+v", i, got.Rules[i], b.Rules[i])
		}
	}
	// 空快照也合法（面板清空所有规则）
	if got, err := Decode(mustEncode(t, snapshot(1))); err != nil || len(got.Rules) != 0 {
		t.Fatalf("空快照：%+v %v", got, err)
	}
}

func TestEncodeRejectsBadBundles(t *testing.T) {
	ok := deny(1, "203.0.113.0/24", LevelTemp, time.Hour)
	cases := map[string]Bundle{
		"seq 0":              {Kind: Snapshot, Seq: 0},
		"snapshot with base": {Kind: Snapshot, Seq: 2, BaseSeq: 1},
		"delta base 0":       {Kind: Delta, Seq: 2},
		"delta base ≥ seq":   {Kind: Delta, Seq: 2, BaseSeq: 2},
		"unknown kind":       {Kind: 7, Seq: 1},
		"remove in snapshot": snapshot(1, Rule{Op: Remove, ID: 5}),
		"remove with level":  {Kind: Delta, Seq: 2, BaseSeq: 1, Rules: []Rule{{Op: Remove, ID: 5, Level: 4}}},
		"id 0":               snapshot(1, deny(0, "203.0.113.0/24", LevelTemp, time.Hour)),
		"duplicate id":       snapshot(1, ok, ok),
		"level 3":            snapshot(1, deny(1, "203.0.113.0/24", 3, time.Hour)),
		"level 6":            snapshot(1, deny(1, "203.0.113.0/24", 6, time.Hour)),
		"ttl too short":      snapshot(1, deny(1, "203.0.113.0/24", 4, time.Second*59)),
		"ttl too long":       snapshot(1, deny(1, "203.0.113.0/24", 4, MaxTTL+time.Second)),
		"ttl fractional":     snapshot(1, deny(1, "203.0.113.0/24", 4, time.Minute+time.Millisecond)),
		"host bits set":      snapshot(1, deny(1, "203.0.113.7/24", 4, time.Hour)),
		"v4 too wide":        snapshot(1, deny(1, "10.0.0.0/7", 4, time.Hour)),
		"v6 too wide":        snapshot(1, deny(1, "2000::/15", 4, time.Hour)),
		"v4-mapped":          snapshot(1, Rule{Op: Deny, Level: 4, Prefix: pfx("::ffff:203.0.113.0/120"), TTL: time.Hour, ID: 1}),
		"zero prefix":        snapshot(1, Rule{Op: Deny, Level: 4, TTL: time.Hour, ID: 1}),
		"unknown op":         snapshot(1, Rule{Op: 9, Level: 4, Prefix: pfx("203.0.113.0/24"), TTL: time.Hour, ID: 1}),
		"too many rules":     snapshot(1, make([]Rule, MaxRules+1)...),
	}
	for name, b := range cases {
		if _, err := Encode(b); err == nil {
			t.Errorf("%s：应被拒绝", name)
		}
	}
}

// 解码比编码更严：手工改字节造出的非法包必须被拒绝，且不 panic。
func TestDecodeStrictness(t *testing.T) {
	good := mustEncode(t, snapshot(5, deny(1, "203.0.113.0/24", LevelTemp, time.Hour), deny(2, "2001:db8::/32", LevelLong, time.Hour)))
	reseal := func(body []byte) []byte {
		sum := sha256.Sum256(body)
		return append(append([]byte(nil), body...), sum[:]...)
	}
	body := func() []byte { return append([]byte(nil), good[:len(good)-trailerSize]...) }

	mut := map[string]func([]byte) []byte{
		"bad magic":         func(b []byte) []byte { b[0] = 'X'; return reseal(b) },
		"version 2":         func(b []byte) []byte { b[4] = 2; return reseal(b) },
		"reserved set":      func(b []byte) []byte { b[6] = 1; return reseal(b) },
		"unknown kind":      func(b []byte) []byte { b[5] = 9; return reseal(b) },
		"count too big":     func(b []byte) []byte { binary.BigEndian.PutUint32(b[32:36], 3); return reseal(b) },
		"count too small":   func(b []byte) []byte { binary.BigEndian.PutUint32(b[32:36], 1); return reseal(b) },
		"count huge":        func(b []byte) []byte { binary.BigEndian.PutUint32(b[32:36], 1<<31); return reseal(b) },
		"trailing byte":     func(b []byte) []byte { return reseal(append(b, 0)) },
		"truncated body":    func(b []byte) []byte { return reseal(b[:len(b)-3]) },
		"family 5":          func(b []byte) []byte { b[headerSize+2] = 5; return reseal(b) },
		"prefix len 99":     func(b []byte) []byte { b[headerSize+3] = 99; return reseal(b) },
		"host bits":         func(b []byte) []byte { b[headerSize+recordFixed+3] = 1; return reseal(b) },
		"level 3":           func(b []byte) []byte { b[headerSize+1] = 3; return reseal(b) },
		"ttl 0":             func(b []byte) []byte { binary.BigEndian.PutUint32(b[headerSize+4:], 0); return reseal(b) },
		"id 0":              func(b []byte) []byte { binary.BigEndian.PutUint64(b[headerSize+8:], 0); return reseal(b) },
		"dup id":            func(b []byte) []byte { binary.BigEndian.PutUint64(b[headerSize+recordFixed+4+8:], 1); return reseal(b) },
		"snapshot has base": func(b []byte) []byte { binary.BigEndian.PutUint64(b[16:24], 1); return reseal(b) },
	}
	for name, f := range mut {
		if _, err := Decode(f(body())); err == nil {
			t.Errorf("%s：应被拒绝", name)
		}
	}
	// 校验和：改任何一个字节都不过
	for i := range good {
		bad := append([]byte(nil), good...)
		bad[i] ^= 0x01
		if _, err := Decode(bad); err == nil {
			t.Fatalf("改第 %d 字节没被发现", i)
		}
	}
	if _, err := Decode(nil); err == nil {
		t.Fatal("空输入")
	}
	if _, err := Decode(good[:10]); err == nil {
		t.Fatal("太短")
	}
	if _, err := Decode(make([]byte, MaxBundle+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("超大应是 ErrTooLarge：%v", err)
	}
	if _, err := Decode(append(append([]byte(nil), good[:len(good)-1]...), good[len(good)-1]^1)); !errors.Is(err, ErrChecksum) {
		t.Fatal("校验和错应是 ErrChecksum")
	}
	// 声明了很多条但只有几十字节的小包不能撑起内存
	huge := body()
	binary.BigEndian.PutUint32(huge[32:36], MaxRules)
	allocs := testing.AllocsPerRun(10, func() { _, _ = Decode(reseal(huge)) })
	if allocs > 20 {
		t.Fatalf("小包声明大条数时不该大量分配：%v", allocs)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(mustEncodeF(f, snapshot(1)))
	f.Add(mustEncodeF(f, snapshot(5, deny(1, "203.0.113.0/24", LevelTemp, time.Hour), deny(2, "2001:db8::/32", LevelLong, time.Hour))))
	f.Add(mustEncodeF(f, Bundle{Kind: Delta, Seq: 3, BaseSeq: 2, Rules: []Rule{{Op: Remove, ID: 4}, deny(5, "10.0.0.0/8", LevelTemp, time.Minute)}}))
	f.Add([]byte("PDRB"))
	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := Decode(data)
		if err != nil {
			return
		}
		// 能解出来的包，重新编码必须得到同一个字节串（解码是编码的逆）
		again, err := Encode(b)
		if err != nil {
			t.Fatalf("解出来的包编不回去：%v", err)
		}
		if !bytes.Equal(again, data) {
			t.Fatalf("重新编码不一致")
		}
	})
}

func mustEncodeF(f *testing.F, b Bundle) []byte {
	f.Helper()
	raw, err := Encode(b)
	if err != nil {
		f.Fatal(err)
	}
	return raw
}

func TestSignVerify(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw := mustEncode(t, snapshot(1, deny(1, "203.0.113.0/24", LevelTemp, time.Hour)))
	sig := Sign(priv, raw)
	if err := Verify(pub, raw, sig); err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), raw...)
	tampered[headerSize] ^= 1
	if Verify(pub, tampered, sig) == nil {
		t.Fatal("包被改了应验签失败")
	}
	otherPub, _, _ := ed25519.GenerateKey(nil)
	if Verify(otherPub, raw, sig) == nil {
		t.Fatal("别人的公钥应验签失败")
	}
	for _, bad := range [][]byte{nil, sig[:10], append(sig, 0)} {
		if Verify(pub, raw, bad) == nil {
			t.Fatal("签名长度不对应失败")
		}
	}
	if Verify(nil, raw, sig) == nil || Verify(pub[:5], raw, sig) == nil {
		t.Fatal("公钥长度不对应失败")
	}
	// 域分隔：同一把钥匙对裸字节的签名不能当规则包签名用
	if Verify(pub, raw, ed25519.Sign(priv, raw)) == nil {
		t.Fatal("没带域前缀的签名不该通过")
	}
	if id := KeyID(pub); len(id) != 16 || id != KeyID(pub) || id == KeyID(otherPub) {
		t.Fatalf("钥匙 id %q", id)
	}
}

type naiveEntry = Entry

// naive 是参考实现：线性扫描，最长前缀优先，同前缀按 better 取。
func naive(entries []naiveEntry, a netip.Addr, now time.Time) (Match, bool) {
	a = a.Unmap()
	var best *naiveEntry
	for i := range entries {
		e := &entries[i]
		if !now.Before(e.Deadline) || !e.Prefix.Masked().Contains(a) {
			continue
		}
		if best == nil || e.Prefix.Bits() > best.Prefix.Bits() ||
			e.Prefix.Bits() == best.Prefix.Bits() && e.Prefix.Masked() == best.Prefix.Masked() && better(slotOf(*e), slotOf(*best)) {
			best = e
		}
	}
	if best == nil {
		return Match{}, false
	}
	return Match{ID: best.ID, Level: best.Level, Reason: best.Reason}, true
}

func slotOf(e Entry) slot {
	return slot{id: e.ID, level: e.Level, reason: e.Reason, deadline: e.Deadline}
}

func randAddr(r *rand.Rand, v6 bool) netip.Addr {
	if v6 {
		var b [16]byte
		b[0], b[1] = 0x20, 0x01
		b[2], b[3] = byte(r.Intn(3)), byte(r.Intn(3))
		for i := 4; i < 16; i++ {
			b[i] = byte(r.Intn(4))
		}
		return netip.AddrFrom16(b)
	}
	return netip.AddrFrom4([4]byte{byte(10 + r.Intn(2)), byte(r.Intn(4)), byte(r.Intn(4)), byte(r.Intn(8))})
}

// 属性测试：随机前缀与随机查询，匹配表与线性参考实现逐项对照（含已过期、同前缀不同级别、v4 映射写法）。
func TestMatcherMatchesNaive(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for round := 0; round < 40; round++ {
		var entries []Entry
		for i := 0; i < 1+r.Intn(60); i++ {
			v6 := r.Intn(3) == 0
			a := randAddr(r, v6)
			bits := 8 + r.Intn(25)
			if v6 {
				bits = 16 + r.Intn(113)
			}
			p := netip.PrefixFrom(a, bits).Masked()
			dl := t0.Add(time.Duration(r.Intn(120)-30) * time.Minute) // 一部分已过期
			entries = append(entries, Entry{ID: uint64(i + 1), Level: uint8(4 + r.Intn(2)), Prefix: p, Reason: uint16(i), Deadline: dl})
		}
		set := Compile(entries)
		for q := 0; q < 400; q++ {
			a := randAddr(r, r.Intn(3) == 0)
			if !a.Is6() && r.Intn(5) == 0 {
				a = netip.AddrFrom16(a.As16()) // ::ffff:a.b.c.d
			}
			want, wok := naive(entries, a, t0)
			got, gok := set.Lookup(a, t0)
			if wok != gok || wok && (got.Level != want.Level) {
				t.Fatalf("round %d：%v → 表 %v/%v，参考 %v/%v", round, a, got, gok, want, wok)
			}
			if gok {
				// 命中的那条必须真的覆盖这个地址且没过期
				var found bool
				for _, e := range entries {
					if e.ID == got.ID {
						found = e.Prefix.Contains(a.Unmap()) && t0.Before(e.Deadline)
					}
				}
				if !found {
					t.Fatalf("命中了不覆盖该地址或已过期的规则 %d", got.ID)
				}
			}
		}
	}
}

func TestMatcherEdges(t *testing.T) {
	var nilSet *Set
	if _, ok := nilSet.Lookup(addr("1.2.3.4"), t0); ok || nilSet.Len() != 0 {
		t.Fatal("nil 表应未命中")
	}
	if _, ok := Compile(nil).Lookup(addr("1.2.3.4"), t0); ok {
		t.Fatal("空表应未命中")
	}
	s := Compile([]Entry{
		{ID: 1, Level: 4, Prefix: pfx("203.0.113.0/24"), Deadline: t0.Add(time.Hour)},
		{ID: 2, Level: 5, Prefix: pfx("203.0.113.7/32"), Deadline: t0.Add(time.Minute)},
		{ID: 3, Level: 4, Prefix: pfx("2001:db8:1:2::/64"), Deadline: t0.Add(time.Hour)},
		{ID: 4, Level: 4, Prefix: pfx("2001:db8::/32"), Deadline: t0.Add(time.Hour)},
	})
	if m, ok := s.Lookup(addr("203.0.113.7"), t0); !ok || m.ID != 2 || m.Level != 5 {
		t.Fatalf("最长前缀优先：%+v", m)
	}
	// 最长的过期了，退回较短且没过期的
	if m, ok := s.Lookup(addr("203.0.113.7"), t0.Add(2*time.Minute)); !ok || m.ID != 1 {
		t.Fatalf("过期的 /32 之后应落到 /24：%+v", m)
	}
	if _, ok := s.Lookup(addr("203.0.113.7"), t0.Add(2*time.Hour)); ok {
		t.Fatal("全过期应未命中")
	}
	// 到期时刻整点：不再命中（Before 严格）
	if _, ok := s.Lookup(addr("203.0.113.9"), t0.Add(time.Hour)); ok {
		t.Fatal("恰在到期时刻应已失效")
	}
	if m, ok := s.Lookup(addr("::ffff:203.0.113.200"), t0); !ok || m.ID != 1 {
		t.Fatalf("v4 映射写法按 v4 查：%+v", m)
	}
	if m, ok := s.Lookup(addr("2001:db8:1:2:ffff::1"), t0); !ok || m.ID != 3 {
		t.Fatalf("v6 /64 优先于 /32：%+v", m)
	}
	if m, ok := s.Lookup(addr("2001:db8:ffff::1"), t0); !ok || m.ID != 4 {
		t.Fatalf("v6 /32：%+v", m)
	}
	if _, ok := s.Lookup(addr("2001:dead::1"), t0); ok {
		t.Fatal("无关 v6")
	}
	if _, ok := s.Lookup(netip.Addr{}, t0); ok {
		t.Fatal("无效地址")
	}
	if _, ok := s.Lookup(addr("fe80::1%eth0"), t0); ok {
		t.Fatal("zone 不影响，但也不该命中")
	}
	// 同前缀多条：级别高的优先，同级别到期晚的优先
	s = Compile([]Entry{
		{ID: 1, Level: 4, Prefix: pfx("198.51.100.0/24"), Deadline: t0.Add(10 * time.Hour)},
		{ID: 2, Level: 5, Prefix: pfx("198.51.100.0/24"), Deadline: t0.Add(time.Hour)},
		{ID: 3, Level: 4, Prefix: pfx("192.0.2.0/24"), Deadline: t0.Add(time.Hour)},
		{ID: 4, Level: 4, Prefix: pfx("192.0.2.0/24"), Deadline: t0.Add(2 * time.Hour)},
	})
	if m, _ := s.Lookup(addr("198.51.100.1"), t0); m.ID != 2 {
		t.Fatalf("高级别优先：%+v", m)
	}
	if m, _ := s.Lookup(addr("192.0.2.1"), t0); m.ID != 4 {
		t.Fatalf("到期晚的优先：%+v", m)
	}
	if s.Len() != 2 {
		t.Fatalf("同前缀合并后应 2 条，得 %d", s.Len())
	}
}

// 热路径不分配（I8）。
func TestLookupAllocatesNothing(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	var entries []Entry
	for i := 0; i < 5000; i++ {
		entries = append(entries, Entry{ID: uint64(i + 1), Level: 4, Prefix: netip.PrefixFrom(randAddr(r, i%4 == 0), 24+r.Intn(8)).Masked(), Deadline: t0.Add(time.Hour)})
	}
	s := Compile(entries)
	addrs := []netip.Addr{addr("10.1.2.3"), addr("203.0.113.9"), addr("2001:db8::1"), addr("::ffff:10.0.0.1")}
	if n := testing.AllocsPerRun(1000, func() {
		for _, a := range addrs {
			s.Lookup(a, t0)
		}
	}); n != 0 {
		t.Fatalf("Lookup 每次分配 %v", n)
	}
}

// 10 万条前缀的内存与查询耗时：记录实测值，并设一个宽松的上限防止回归（实测值写进 docs/node-defense/RESEARCH.md）。
func TestHundredThousandPrefixes(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	r := rand.New(rand.NewSource(3))
	entries := make([]Entry, 0, 100_000)
	for i := 0; i < 100_000; i++ {
		v6 := i%5 == 0
		bits := 24 + r.Intn(9)
		if v6 {
			bits = 48 + r.Intn(17)
		}
		a := randAddr(r, v6)
		if v6 {
			b := a.As16()
			for j := 4; j < 8; j++ {
				b[j] = byte(r.Intn(256))
			}
			a = netip.AddrFrom16(b)
		} else {
			b := a.As4()
			b[1], b[2] = byte(r.Intn(256)), byte(r.Intn(256))
			a = netip.AddrFrom4(b)
		}
		entries = append(entries, Entry{ID: uint64(i + 1), Level: 4, Prefix: netip.PrefixFrom(a, bits).Masked(), Deadline: t0.Add(time.Hour)})
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	s := Compile(entries)
	runtime.GC()
	runtime.ReadMemStats(&after)
	used := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("10 万条前缀：约 %d MB 堆，%d 条（合并后）", used>>20, s.Len())
	if used > 64<<20 {
		t.Fatalf("10 万条前缀占 %d MB，超过 64 MB 预算", used>>20)
	}
	start := time.Now()
	const q = 200_000
	hits := 0
	for i := 0; i < q; i++ {
		if _, ok := s.Lookup(randAddr(r, i%5 == 0), t0); ok {
			hits++
		}
	}
	per := time.Since(start) / q
	t.Logf("查询约 %v/次，命中 %d/%d", per, hits, q)
	if per > 5*time.Microsecond {
		t.Fatalf("查询太慢：%v/次", per)
	}
	runtime.KeepAlive(s)
	runtime.KeepAlive(entries)
}

func TestTableSnapshotAndDelta(t *testing.T) {
	tb := NewTable()
	if tb.Current().Len() != 0 || tb.Seq() != 0 {
		t.Fatal("初始为空")
	}
	res, err := tb.Apply(snapshot(5, deny(1, "203.0.113.0/24", 4, time.Hour), deny(2, "198.51.100.0/24", 5, time.Hour)), t0, nil)
	if err != nil || res.Seq != 5 || res.Added != 2 || res.Rules != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, ok := tb.Current().Lookup(addr("203.0.113.9"), t0); !ok {
		t.Fatal("应命中")
	}
	// 旧 seq、同 seq：拒绝且不动
	for _, seq := range []uint64{5, 4, 1} {
		if _, err := tb.Apply(snapshot(seq), t0, nil); !errors.Is(err, ErrStale) {
			t.Fatalf("seq %d 应 ErrStale：%v", seq, err)
		}
	}
	if tb.Current().Len() != 2 {
		t.Fatal("拒绝后旧表不该变")
	}
	// 增量 base 对不上：要快照
	if _, err := tb.Apply(Bundle{Kind: Delta, Seq: 7, BaseSeq: 6, Rules: []Rule{deny(3, "192.0.2.0/24", 4, time.Hour)}}, t0, nil); !errors.Is(err, ErrNeedSnapshot) {
		t.Fatalf("应 ErrNeedSnapshot：%v", err)
	}
	// 增量：加一条、删一条、删一条不存在的、覆盖一条已有的（同 id 换前缀）
	res, err = tb.Apply(Bundle{Kind: Delta, Seq: 6, BaseSeq: 5, Rules: []Rule{
		deny(3, "192.0.2.0/24", 4, time.Hour), {Op: Remove, ID: 2}, {Op: Remove, ID: 777}, deny(1, "203.0.114.0/24", 4, time.Hour),
	}}, t0.Add(time.Minute), nil)
	if err != nil || res.Added != 2 || res.Removed != 1 || res.Rules != 2 || tb.Seq() != 6 {
		t.Fatalf("%+v %v", res, err)
	}
	now := t0.Add(time.Minute)
	for a, want := range map[string]bool{"192.0.2.5": true, "203.0.114.5": true, "203.0.113.9": false, "198.51.100.9": false} {
		if _, ok := tb.Current().Lookup(addr(a), now); ok != want {
			t.Fatalf("%s 命中=%v，应为 %v", a, ok, want)
		}
	}
	// 快照整个替换
	if _, err := tb.Apply(snapshot(10, deny(9, "10.9.0.0/16", 4, time.Hour)), now, nil); err != nil || tb.Current().Len() != 1 {
		t.Fatalf("快照应整个替换：%v", err)
	}
	// 增量时顺手清掉已到期的
	late := now.Add(2 * time.Hour)
	if _, err := tb.Apply(Bundle{Kind: Delta, Seq: 11, BaseSeq: 10, Rules: []Rule{deny(10, "10.10.0.0/16", 4, time.Hour)}}, late, nil); err != nil || tb.Current().Len() != 1 {
		t.Fatalf("到期的应被清掉：%v len=%d", err, tb.Current().Len())
	}
	// 到期以收到的时刻起算：ttl 一小时，59 分钟还有效，61 分钟失效
	if _, ok := tb.Current().Lookup(addr("10.10.1.1"), late.Add(59*time.Minute)); !ok {
		t.Fatal("59 分钟应有效")
	}
	if _, ok := tb.Current().Lookup(addr("10.10.1.1"), late.Add(61*time.Minute)); ok {
		t.Fatal("61 分钟应失效")
	}
}

func TestTableEntriesSkipsExpiredAndReturnsCopies(t *testing.T) {
	tb := NewTable()
	if got := tb.Entries(t0); len(got) != 0 {
		t.Fatalf("空表应无条目：%v", got)
	}
	if _, err := tb.Apply(snapshot(1, deny(1, "203.0.113.0/24", 4, time.Hour), deny(2, "198.51.100.0/24", 5, 2*time.Hour)), t0, nil); err != nil {
		t.Fatal(err)
	}
	got := tb.Entries(t0.Add(30 * time.Minute))
	if len(got) != 2 {
		t.Fatalf("两条都没过期：%v", got)
	}
	got = tb.Entries(t0.Add(90 * time.Minute))
	if len(got) != 1 || got[0].ID != 2 || got[0].Level != 5 || got[0].Prefix != pfx("198.51.100.0/24") || got[0].Reason != 7 {
		t.Fatalf("只剩第二条：%+v", got)
	}
	if got := tb.Entries(t0.Add(2 * time.Hour)); len(got) != 0 {
		t.Fatalf("到期时刻本身已过期：%v", got)
	}
	got = tb.Entries(t0)
	got[0].Level = 9
	for _, e := range tb.Entries(t0) {
		if e.Level == 9 {
			t.Fatal("返回的应是副本")
		}
	}
}

func TestTableCap(t *testing.T) {
	tb := NewTable()
	var rules []Rule
	for i := 0; i < MaxRules; i++ {
		rules = append(rules, Rule{Op: Deny, Level: 4, Prefix: netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(10 + i>>16), byte(i >> 8), byte(i), 0}), 24), TTL: time.Hour, ID: uint64(i + 1)})
	}
	if _, err := tb.Apply(Bundle{Kind: Snapshot, Seq: 1, Rules: rules}, t0, nil); err != nil {
		t.Fatal(err)
	}
	// 再用增量加 10 万条（id 不同）→ 20 万整，刚好到上限；再加 1 条就超
	more := make([]Rule, 0, MaxRules)
	for i := 0; i < MaxRules; i++ {
		more = append(more, Rule{Op: Deny, Level: 4, Prefix: netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(12 + i>>16), byte(i >> 8), byte(i), 0}), 24), TTL: time.Hour, ID: uint64(MaxRules + i + 1)})
	}
	if _, err := tb.Apply(Bundle{Kind: Delta, Seq: 2, BaseSeq: 1, Rules: more}, t0, nil); err != nil {
		t.Fatal(err)
	}
	over := []Rule{{Op: Deny, Level: 4, Prefix: pfx("12.0.0.0/24"), TTL: time.Hour, ID: 999999}}
	if _, err := tb.Apply(Bundle{Kind: Delta, Seq: 3, BaseSeq: 2, Rules: over}, t0, nil); !errors.Is(err, ErrTableFull) {
		t.Fatalf("应 ErrTableFull：%v", err)
	}
	if tb.Seq() != 2 || tb.Current().Len() != MaxTableRules {
		t.Fatal("拒绝后旧表不该变")
	}
}

func TestBreaker(t *testing.T) {
	var auth []netip.Addr
	for i := 0; i < 400; i++ {
		auth = append(auth, netip.AddrFrom4([4]byte{100, 64, byte(i >> 8), byte(i)}))
	}
	br := AuthBreaker{Sources: func() []netip.Addr { return auth }}
	tb := NewTable()
	// 不碰任何认证来源：放行
	if _, err := tb.Apply(snapshot(1, deny(1, "203.0.113.0/24", 4, time.Hour)), t0, br); err != nil {
		t.Fatal(err)
	}
	// 命中 2 个（2×200=400，不大于 400）：刚好放行；命中 3 个：拒收
	two := snapshot(2, deny(1, "203.0.113.0/24", 4, time.Hour), deny(2, "100.64.0.0/31", 4, time.Hour))
	if _, err := tb.Apply(two, t0, br); err != nil {
		t.Fatalf("0.5%% 整放行：%v", err)
	}
	three := snapshot(3, deny(2, "100.64.0.0/30", 4, time.Hour)) // 命中 4 个：0..3
	_, err := tb.Apply(three, t0, br)
	var be *BreakerError
	if !errors.As(err, &be) || be.Hits != 4 || be.Sources != 400 {
		t.Fatalf("应被断路器拒收：%v", err)
	}
	// 日志里要能看出是谁：最多 3 个，按遇到的顺序，写在原因后面
	if len(be.Sample) != breakerSampleMax || !strings.Contains(err.Error(), "，例如 "+be.Sample[0].String()) {
		t.Fatalf("拒收原因应带命中来源样例：%v %v", be.Sample, err)
	}
	if (&BreakerError{Hits: 1, Sources: 5}).Error() != "defrules: 断路器拒收：规则会命中 1 个近期认证成功的来源（共 5 个）" {
		t.Fatal("没有样例时文案不变")
	}
	if tb.Seq() != 2 {
		t.Fatal("拒收后版本与旧表都不该变")
	}
	if _, ok := tb.Current().Lookup(addr("100.64.0.1"), t0); ok != true {
		// seq 2 的规则 100.64.0.0/31 覆盖 .0 与 .1
		t.Fatal("旧表应保留")
	}
	if _, ok := tb.Current().Lookup(addr("100.64.0.3"), t0); ok {
		t.Fatal("被拒收的规则不该生效")
	}
	// 来源很少时一个命中也拒收
	few := AuthBreaker{Sources: func() []netip.Addr { return auth[:50] }}
	if _, err := NewTable().Apply(snapshot(1, deny(1, "100.64.0.0/32", 4, time.Hour)), t0, few); !errors.As(err, &be) {
		t.Fatalf("50 个来源命中 1 个应拒收：%v", err)
	}
	// 没有来源数据（刚启动）、没装配：放行
	if _, err := NewTable().Apply(snapshot(1, deny(1, "100.64.0.0/16", 4, time.Hour)), t0, AuthBreaker{Sources: func() []netip.Addr { return nil }}); err != nil {
		t.Fatalf("无依据应放行：%v", err)
	}
	if _, err := NewTable().Apply(snapshot(1, deny(1, "100.64.0.0/16", 4, time.Hour)), t0, AuthBreaker{}); err != nil {
		t.Fatalf("未装配应放行：%v", err)
	}
	// 只删不加不会触发
	if _, err := tb.Apply(Bundle{Kind: Delta, Seq: 4, BaseSeq: 2, Rules: []Rule{{Op: Remove, ID: 2}}}, t0, br); err != nil {
		t.Fatal(err)
	}
}

// 校验和挡掉了绝大多数乱输入，让模糊测试进不到字段解析；这个目标自己补上正确的校验和，直接打解析路径。
func FuzzDecodeSealed(f *testing.F) {
	seed := mustEncodeF(f, snapshot(5, deny(1, "203.0.113.0/24", LevelTemp, time.Hour), deny(2, "2001:db8::/32", LevelLong, time.Hour)))
	f.Add(seed[:len(seed)-trailerSize])
	f.Add(mustEncodeF(f, Bundle{Kind: Delta, Seq: 3, BaseSeq: 2, Rules: []Rule{{Op: Remove, ID: 4}, deny(5, "10.0.0.0/8", LevelTemp, time.Minute)}})[:headerSize+recordFixed*2+8+trailerSize-trailerSize])
	f.Fuzz(func(t *testing.T, body []byte) {
		sum := sha256.Sum256(body)
		data := append(append([]byte(nil), body...), sum[:]...)
		b, err := Decode(data)
		if err != nil {
			return
		}
		again, err := Encode(b)
		if err != nil || !bytes.Equal(again, data) {
			t.Fatalf("解出来的包必须能原样编回去：%v", err)
		}
		// 解出来的每条规则都合规（上限、前缀宽度、ttl）
		for _, r := range b.Rules {
			if err := r.validate(b.Kind); err != nil {
				t.Fatalf("解出了不合规的规则：%v", err)
			}
		}
	})
}

// 补边界：保留位的第二个字节、版本 0、删除记录的占位字段、地址族与地址长度必须配套、条数上限的错误种类、小包声明大条数的内存。
func TestDecodeMoreStrictness(t *testing.T) {
	reseal := func(body []byte) []byte {
		sum := sha256.Sum256(body)
		return append(append([]byte(nil), body...), sum[:]...)
	}
	v4 := mustEncode(t, snapshot(5, deny(1, "203.0.113.0/24", LevelTemp, time.Hour)))
	v6 := mustEncode(t, snapshot(5, deny(2, "2001:db8::/32", LevelLong, time.Hour)))
	del := mustEncode(t, Bundle{Kind: Delta, Seq: 6, BaseSeq: 5, Rules: []Rule{{Op: Remove, ID: 9}}})
	body := func(raw []byte) []byte { return append([]byte(nil), raw[:len(raw)-trailerSize]...) }

	bad := map[string][]byte{}
	b := body(v4)
	b[7] = 1
	bad["reserved byte 7"] = reseal(b)
	b = body(v4)
	b[4] = 0
	bad["version 0"] = reseal(b)
	b = body(v6)
	b[headerSize+2] = 5
	bad["family 5 on a 16-byte address"] = reseal(b)
	b = body(v6)
	b[headerSize+2] = 0
	bad["family 0"] = reseal(b)
	b = body(del)
	b[headerSize+3] = 8
	bad["remove with prefix len"] = reseal(b)
	b = body(del)
	b[headerSize+recordFixed+1] = 1
	bad["remove with nonzero address"] = reseal(b)
	b = body(del)
	b[headerSize+2] = 6
	bad["remove with family 6"] = reseal(b)
	for name, raw := range bad {
		if _, err := Decode(raw); err == nil {
			t.Errorf("%s：应被拒绝", name)
		}
	}
	if _, err := Decode(del); err != nil {
		t.Fatalf("正常的删除包要能解开：%v", err)
	}

	// 条数上限：MaxRules+1 条合规规则的包，错误要是 ErrTooLarge（不是笼统的格式错误）
	var over []byte
	over = append(over, magic...)
	over = append(over, Version, byte(Snapshot), 0, 0)
	over = binary.BigEndian.AppendUint64(over, 1)
	over = binary.BigEndian.AppendUint64(over, 0)
	over = binary.BigEndian.AppendUint64(over, uint64(t0.Unix()))
	over = binary.BigEndian.AppendUint32(over, MaxRules+1)
	for i := 0; i <= MaxRules; i++ {
		over = append(over, byte(Deny), 4, 4, 24)
		over = binary.BigEndian.AppendUint32(over, 3600)
		over = binary.BigEndian.AppendUint64(over, uint64(i+1))
		over = binary.BigEndian.AppendUint16(over, 0)
		over = append(over, 10, byte(i>>8), byte(i), 0)
	}
	if _, err := Decode(reseal(over)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("超过条数上限应 ErrTooLarge：%v", err)
	}

	// 只有几十字节却声明 10 万条：解码不能先按声明的条数分配
	small := body(v4)
	binary.BigEndian.PutUint32(small[32:36], MaxRules)
	sealed := reseal(small)
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	_, _ = Decode(sealed)
	runtime.ReadMemStats(&m1)
	if got := m1.TotalAlloc - m0.TotalAlloc; got > 64<<10 {
		t.Fatalf("小包声明大条数时分配了 %d 字节", got)
	}
}

func TestLookupZeroAddrDoesNotMatchLowPrefixes(t *testing.T) {
	s := Compile([]Entry{{ID: 1, Level: 4, Prefix: netip.PrefixFrom(netip.IPv6Unspecified(), 16), Deadline: t0.Add(time.Hour)}})
	if _, ok := s.Lookup(netip.Addr{}, t0); ok {
		t.Fatal("无效地址不该命中任何规则")
	}
	if _, ok := s.Lookup(netip.IPv6Unspecified(), t0); !ok {
		t.Fatal("::/16 应覆盖 ::")
	}
}

func TestDeltaBaseMustEqualCurrent(t *testing.T) {
	tb := NewTable()
	for seq := uint64(5); seq <= 6; seq++ {
		if _, err := tb.Apply(snapshot(seq, deny(1, "203.0.113.0/24", 4, time.Hour)), t0, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tb.Apply(Bundle{Kind: Delta, Seq: 8, BaseSeq: 5, Rules: []Rule{{Op: Remove, ID: 1}}}, t0, nil); !errors.Is(err, ErrNeedSnapshot) {
		t.Fatalf("base 比当前小也要重来：%v", err)
	}
	if tb.Current().Len() != 1 {
		t.Fatal("旧表不该变")
	}
}
