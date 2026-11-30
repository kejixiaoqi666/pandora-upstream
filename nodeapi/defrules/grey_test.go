package defrules

import (
	"errors"
	"net/netip"
	"testing"
	"time"
)

func grey(id uint64, p string, level uint8, ttl time.Duration) Rule {
	return Rule{Op: Grey, Level: level, Prefix: pfx(p), TTL: ttl, ID: id, Reason: 9}
}

// 灰名单规则的往返、范围校验：级别只有 L2/L3，TTL 最长一天，前缀规则与丢弃规则一致。
func TestGreyRoundTripAndValidation(t *testing.T) {
	b := snapshot(3,
		grey(1, "198.51.100.0/24", LevelDegrade, time.Hour),
		grey(2, "2001:db8:5::/48", LevelTarpit, MaxGreyTTL),
		deny(3, "203.0.113.0/24", LevelTemp, time.Hour),
	)
	got, err := Decode(mustEncode(t, b))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rules) != 3 || got.Rules[0].Op != Grey || got.Rules[0].Level != LevelDegrade || got.Rules[0].Prefix != pfx("198.51.100.0/24") ||
		got.Rules[1].Op != Grey || got.Rules[1].Prefix != pfx("2001:db8:5::/48") || got.Rules[1].TTL != MaxGreyTTL || got.Rules[2].Op != Deny {
		t.Fatalf("往返不一致：%+v", got.Rules)
	}

	bad := map[string]Rule{
		"级别 0":       grey(1, "198.51.100.0/24", 0, time.Hour),
		"级别 1":       grey(1, "198.51.100.0/24", 1, time.Hour),
		"级别 4（丢弃）":   grey(1, "198.51.100.0/24", LevelTemp, time.Hour),
		"级别 5（封禁）":   grey(1, "198.51.100.0/24", LevelLong, time.Hour),
		"TTL 太短":     grey(1, "198.51.100.0/24", LevelDegrade, time.Second*59),
		"TTL 超过一天":   grey(1, "198.51.100.0/24", LevelDegrade, MaxGreyTTL+time.Second),
		"TTL 非整秒":    grey(1, "198.51.100.0/24", LevelDegrade, time.Minute+time.Millisecond),
		"前缀太宽":       grey(1, "10.0.0.0/7", LevelDegrade, time.Hour),
		"id 为 0":     grey(0, "198.51.100.0/24", LevelDegrade, time.Hour),
		"主机位非零":      {Op: Grey, Level: LevelDegrade, Prefix: pfx("198.51.100.1/24"), TTL: time.Hour, ID: 1},
		"v4 映射":      {Op: Grey, Level: LevelDegrade, Prefix: pfx("::ffff:198.51.100.0/120"), TTL: time.Hour, ID: 1},
		"IPv6 太宽":    grey(1, "2000::/15", LevelDegrade, time.Hour),
		"在增量里删灰名单级别": {Op: Remove, Level: LevelDegrade, ID: 1},
	}
	for name, r := range bad {
		if _, err := Encode(snapshot(1, r)); err == nil {
			t.Errorf("%s：应当拒绝", name)
		}
	}
	// 边界值本身合法
	for _, r := range []Rule{
		grey(1, "198.51.100.0/24", LevelDegrade, MinTTL),
		grey(2, "198.51.100.0/24", LevelTarpit, MaxGreyTTL),
		grey(3, "8.0.0.0/8", LevelDegrade, time.Hour),
		grey(4, "2000::/16", LevelDegrade, time.Hour),
	} {
		if _, err := Encode(snapshot(1, r)); err != nil {
			t.Errorf("边界值 %+v 应当合法：%v", r, err)
		}
	}
	// 丢弃规则的 TTL 上限仍是 30 天，灰名单收紧不影响它
	if _, err := Encode(snapshot(1, deny(1, "203.0.113.0/24", LevelLong, MaxTTL))); err != nil {
		t.Errorf("丢弃规则的 30 天 TTL 应当合法：%v", err)
	}
}

// 灰名单与丢弃规则分开存：更长前缀的灰名单条目不能遮住更短前缀的丢弃规则，灰名单也不能进丢弃表与内核层条目。
func TestTableKeepsGreySeparateFromDeny(t *testing.T) {
	tab := NewTable()
	now := t0
	_, err := tab.Apply(snapshot(1,
		deny(1, "203.0.113.0/24", LevelTemp, time.Hour),
		grey(2, "203.0.113.64/26", LevelTarpit, time.Hour),
		grey(3, "198.51.100.0/24", LevelDegrade, time.Hour),
	), now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := tab.Current().Lookup(addr("203.0.113.70"), now); !ok || m.ID != 1 || m.Level != LevelTemp {
		t.Fatalf("丢弃表应当命中 /24 的丢弃规则：%+v %v", m, ok)
	}
	if _, ok := tab.Current().Lookup(addr("198.51.100.5"), now); ok {
		t.Fatal("灰名单条目不该出现在丢弃表里")
	}
	if m, ok := tab.Grey().Lookup(addr("203.0.113.70"), now); !ok || m.ID != 2 || m.Level != LevelTarpit {
		t.Fatalf("灰名单表应当命中 /26：%+v %v", m, ok)
	}
	if m, ok := tab.Grey().Lookup(addr("198.51.100.5"), now); !ok || m.ID != 3 || m.Level != LevelDegrade {
		t.Fatalf("灰名单表应当命中 /24：%+v %v", m, ok)
	}
	if _, ok := tab.Grey().Lookup(addr("203.0.113.5"), now); ok {
		t.Fatal("灰名单表不该命中丢弃规则的前缀")
	}
	es := tab.Entries(now)
	if len(es) != 1 || es[0].ID != 1 {
		t.Fatalf("Entries（给内核层用）只该有丢弃规则：%+v", es)
	}
	if tab.Grey().Len() != 2 || tab.Current().Len() != 1 {
		t.Fatalf("条数不对：灰 %d 丢 %d", tab.Grey().Len(), tab.Current().Len())
	}
	// 到期后不再命中
	later := now.Add(2 * time.Hour)
	if _, ok := tab.Grey().Lookup(addr("198.51.100.5"), later); ok {
		t.Fatal("到期的灰名单规则不该命中")
	}
}

// 增量里可以删灰名单规则，快照整体替换；空表的 Grey 不是 nil。
func TestTableGreyDeltaAndSnapshot(t *testing.T) {
	tab := NewTable()
	if tab.Grey() == nil || tab.Grey().Len() != 0 {
		t.Fatal("空表的 Grey 应当是空集合")
	}
	if _, err := tab.Apply(snapshot(1, grey(1, "198.51.100.0/24", LevelDegrade, time.Hour), grey(2, "192.0.2.0/24", LevelTarpit, time.Hour)), t0, nil); err != nil {
		t.Fatal(err)
	}
	res, err := tab.Apply(Bundle{Kind: Delta, Seq: 2, BaseSeq: 1, Issued: t0, Rules: []Rule{{Op: Remove, ID: 1}}}, t0, nil)
	if err != nil || res.Removed != 1 {
		t.Fatalf("增量删除：%+v %v", res, err)
	}
	if _, ok := tab.Grey().Lookup(addr("198.51.100.5"), t0); ok {
		t.Fatal("被删的灰名单规则不该再命中")
	}
	if _, ok := tab.Grey().Lookup(addr("192.0.2.5"), t0); !ok {
		t.Fatal("没被删的应当还在")
	}
	if _, err := tab.Apply(snapshot(3, deny(9, "203.0.113.0/24", LevelTemp, time.Hour)), t0, nil); err != nil {
		t.Fatal(err)
	}
	if tab.Grey().Len() != 0 {
		t.Fatal("快照整体替换，灰名单应当清空")
	}
}

// 断路器只看丢弃表：灰名单命中认证成功过的来源不算（认证过的来源在节点上本来就不受降级限制）。
func TestBreakerIgnoresGrey(t *testing.T) {
	tab := NewTable()
	br := AuthBreaker{Sources: func() []netip.Addr { return []netip.Addr{addr("198.51.100.5")} }}
	if _, err := tab.Apply(snapshot(1, grey(1, "198.51.100.0/24", LevelDegrade, time.Hour)), t0, br); err != nil {
		t.Fatalf("灰名单不该触发断路器：%v", err)
	}
	_, err := tab.Apply(snapshot(2, deny(2, "198.51.100.0/24", LevelTemp, time.Hour)), t0, br)
	var be *BreakerError
	if !errors.As(err, &be) {
		t.Fatalf("丢弃规则命中认证过的来源应当触发断路器：%v", err)
	}
}

// 同一前缀的多条灰名单规则合并成一条。
func TestTableMergesSamePrefixGrey(t *testing.T) {
	tab := NewTable()
	rules := make([]Rule, 0, 10)
	for i := 0; i < 10; i++ {
		rules = append(rules, grey(uint64(i+1), "198.51.100.0/24", LevelDegrade, time.Hour))
	}
	if _, err := tab.Apply(snapshot(1, rules...), t0, nil); err != nil {
		t.Fatal(err)
	}
	if tab.Grey().Len() != 1 {
		t.Fatalf("同前缀合并后应当是 1 条，得 %d", tab.Grey().Len())
	}
}

// 编码前估的大小与实际一致：IPv4 / IPv6 的丢弃、灰名单、删除记录混在一起，最后一次追加不触发重新分配。
func TestEncodeSizeEstimateExact(t *testing.T) {
	b := Bundle{Kind: Delta, Seq: 5, BaseSeq: 4, Issued: t0, Rules: []Rule{
		grey(1, "198.51.100.0/24", LevelDegrade, time.Hour),
		grey(2, "2001:db8:5::/48", LevelTarpit, time.Hour),
		deny(3, "203.0.113.0/24", LevelTemp, time.Hour),
		deny(4, "2001:db8:9::/48", LevelLong, time.Hour),
		{Op: Remove, ID: 7},
	}}
	enc := mustEncode(t, b)
	if cap(enc) != len(enc) {
		t.Fatalf("估算大小 %d 与实际 %d 不一致", cap(enc), len(enc))
	}
}
