package service

// 源端口规律摘要（DEF-308）的入账、合并与画像：规整规则不碰库，其余用真实的上报入库再读画像。

import (
	"net/netip"
	"testing"
	"time"
)

func portBucket(count uint32, pairs, same, seq uint32) DefenseBucket {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	return DefenseBucket{Source: netip.MustParseAddr("203.0.113.9"), Scenario: 2, Count: count, Inbound: "n1",
		FirstAt: now, LastAt: now, PortPairs: pairs, PortSame: same, PortSeq: seq}
}

func TestMergePortSummaryIsClamped(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name             string
		in               []DefenseBucket
		pairs, same, seq int32
	}{
		{"正常原样保留", []DefenseBucket{portBucket(10, 9, 6, 2)}, 9, 6, 2},
		{"n 个连接至多 n-1 对", []DefenseBucket{portBucket(10, 100, 100, 100)}, 9, 9, 0},
		{"只有一个连接不成对", []DefenseBucket{portBucket(1, 5, 5, 5)}, 0, 0, 0},
		{"相同对数不超过总对数", []DefenseBucket{portBucket(10, 4, 50, 0)}, 4, 4, 0},
		{"顺序对数只能用剩下的", []DefenseBucket{portBucket(10, 9, 5, 50)}, 9, 5, 4},
		{"没有采样保持 0", []DefenseBucket{portBucket(10, 0, 0, 0)}, 0, 0, 0},
		{"同键合并后相加", []DefenseBucket{portBucket(10, 9, 5, 3), portBucket(5, 4, 1, 3)}, 13, 6, 6},
		// 每个桶先各自夹，再相加：脏桶不能拿别的桶的额度
		{"合并时相同对数各桶各夹", []DefenseBucket{portBucket(10, 9, 2, 0), portBucket(10, 4, 50, 0)}, 13, 6, 0},
		{"合并时顺序对数各桶各夹", []DefenseBucket{portBucket(10, 9, 0, 1), portBucket(10, 4, 2, 50)}, 13, 2, 3},
		{"合并溢出夹到上限后仍满足 same+seq<=pairs",
			[]DefenseBucket{portBucket(1<<30, 1<<30-1, 1<<29, 1<<29-1), portBucket(1<<30, 1<<30-1, 1<<29, 1<<29-1)},
			1 << 30, 1 << 30, 0},
	}
	for _, c := range cases {
		rows := mergeDefenseBuckets(c.in, now)
		if len(rows) != 1 {
			t.Fatalf("%s：应合成 1 行，得 %d", c.name, len(rows))
		}
		r := rows[0]
		if r.PortPairs != c.pairs || r.PortSame != c.same || r.PortSeq != c.seq {
			t.Errorf("%s：pairs/same/seq = %d/%d/%d，期望 %d/%d/%d", c.name, r.PortPairs, r.PortSame, r.PortSeq, c.pairs, c.same, c.seq)
		}
		if r.PortSame+r.PortSeq > r.PortPairs {
			t.Errorf("%s：same+seq 超过 pairs：%+v", c.name, r)
		}
	}
}

// 入库到小时汇总、再到画像：固定端口的来源拿到 port_fixed，随机端口的不拿；旧节点（全 0）也不拿。
func TestPortSummaryReachesProfilePG(t *testing.T) {
	svc, e, ctx, _ := newDefenseSettingsEnv(t)
	server := seedTrafficServer(t, ctx, e)
	now := svc.now()
	mk := func(src string, count, pairs, same, seq uint32) DefenseBucket {
		b := profBucket(now, src, 2, count, "n1", false)
		b.PortPairs, b.PortSame, b.PortSeq = pairs, same, seq
		return b
	}
	for seq, bs := range [][]DefenseBucket{
		{mk("203.0.113.50", 10, 9, 9, 0), mk("203.0.113.51", 10, 9, 0, 0), mk("203.0.113.52", 10, 0, 0, 0), mk("203.0.113.53", 30, 29, 0, 29)},
		{mk("203.0.113.50", 10, 9, 9, 0), mk("203.0.113.51", 10, 9, 0, 0), mk("203.0.113.52", 10, 0, 0, 0), mk("203.0.113.53", 30, 29, 0, 29)},
	} {
		r := DefenseReport{BootID: "b1", BatchSeq: uint64(seq + 1), WindowStart: now.Add(-time.Minute), WindowEnd: now, Buckets: bs,
			Stats: DefenseStats{Mode: "enforce", EffectiveLevels: "L2=enforce"}}
		if err := svc.IngestDefense(ctx, server, r); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count(t, ctx, `SELECT port_pairs FROM node_defense_hourly WHERE source = '203.0.113.50'`); n != 18 {
		t.Fatalf("两批的 pairs 应累加成 18，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT port_same FROM node_defense_hourly WHERE source = '203.0.113.50'`); n != 18 {
		t.Fatalf("两批的 same 应累加成 18，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT port_seq FROM node_defense_hourly WHERE source = '203.0.113.50'`); n != 0 {
		t.Fatalf("seq 应为 0，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT port_seq FROM node_defense_hourly WHERE source = '203.0.113.53'`); n != 58 {
		t.Fatalf("两批的 seq 应累加成 58，得 %d", n)
	}
	got := svc.ProfileSources(ctx, []string{"203.0.113.50", "203.0.113.51", "203.0.113.52", "203.0.113.53"})
	if ev, ok := hasEv(got["203.0.113.53"], "port_sequential"); !ok || ev.Points <= 0 {
		t.Fatalf("顺序端口来源应有 port_sequential：%+v", got["203.0.113.53"].Evidence)
	}
	if ev, ok := hasEv(got["203.0.113.50"], "port_fixed"); !ok || ev.Points <= 0 {
		t.Fatalf("固定端口来源应有 port_fixed：%+v", got["203.0.113.50"].Evidence)
	}
	if _, ok := hasEv(got["203.0.113.51"], "port_fixed"); ok {
		t.Fatalf("端口各不相同的来源不该有 port_fixed：%+v", got["203.0.113.51"].Evidence)
	}
	if _, ok := hasEv(got["203.0.113.52"], "port_fixed"); ok {
		t.Fatalf("没有采样的来源不该有 port_fixed：%+v", got["203.0.113.52"].Evidence)
	}
	if f := got["203.0.113.50"].Features; f.PortPairs != 18 || f.PortSame != 18 {
		t.Fatalf("特征里的端口计数不对：%+v", f)
	}
}

// 库里的约束兜底：same+seq 超过 pairs 的行写不进去。
func TestHourlyPortConstraintPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	err := e.exec(ctx, `INSERT INTO node_defense_hourly (hour_start, server_id, source, scenario, event_count, port_pairs, port_same, port_seq)
		VALUES (now(), ?, '203.0.113.1', 1, 5, 3, 2, 2)`, server)
	if err == nil {
		t.Fatal("same+seq > pairs 应被 CHECK 拒绝")
	}
}
