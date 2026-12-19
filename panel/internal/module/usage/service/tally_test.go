package service

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// tid 生成固定的 uuid，n 越大字节序越靠后。
func tid(n int) uuid.UUID {
	id := uuid.MustParse("00000000-0000-7000-8000-000000000000")
	id[15] = byte(n)
	return id
}

// fakeMembers 是 map 实现的名单成员判定。
type fakeMembers map[trafficKey]bool

func (f fakeMembers) Has(nodeID uuid.UUID, uid int64) bool {
	return f[trafficKey{NodeID: nodeID, UID: uid}]
}

func TestValidReportID(t *testing.T) {
	for _, c := range []struct {
		id   string
		want bool
	}{
		{"", false},
		{strings.Repeat("a", 65), false},
		{"has space", false},
		{"a/b", false},
		{"a", true},
		{strings.Repeat("Z", 64), true},
		{"r-1.2:3_x", true},
	} {
		if got := validReportID(c.id); got != c.want {
			t.Errorf("validReportID(%q) = %v", c.id, got)
		}
	}
}

func TestCanonicalTraffic(t *testing.T) {
	a := []TrafficEntry{
		{NodeID: tid(2), UID: 1, Upload: 5, Download: 6},
		{NodeID: tid(1), UID: 9, Upload: 1, Download: 2},
		{NodeID: tid(1), UID: 3, Upload: 7, Download: 0},
	}
	b := []TrafficEntry{a[2], a[0], a[1]}
	sa, da := canonicalTraffic(a)
	sb, db := canonicalTraffic(b)
	if da != db {
		t.Fatal("同一组条目换顺序，摘要应相同")
	}
	for i := range sa {
		if sa[i] != sb[i] {
			t.Fatalf("排序结果不同：%v %v", sa, sb)
		}
	}
	if sa[0].NodeID != tid(1) || sa[0].UID != 3 || sa[2].NodeID != tid(2) {
		t.Fatalf("排序 %v", sa)
	}
	if a[0].NodeID != tid(2) {
		t.Fatal("不该改入参的顺序")
	}
	c := append([]TrafficEntry(nil), a...)
	c[1].Download++
	if _, dc := canonicalTraffic(c); dc == da {
		t.Fatal("改一个字节数，摘要应不同")
	}
	j, err := archiveJSON(sa)
	if err != nil || !strings.HasPrefix(j, `[{"node_id":"`) || !strings.Contains(j, `"upload":7`) {
		t.Fatalf("留档 JSON %s %v", j, err)
	}
	if j, _ := archiveJSON(nil); j != "[]" {
		t.Fatalf("空留档应为 []，得 %s", j)
	}
}

// 带成员的条目：整份都不带编号时摘要与加成员之前的算法逐字节一致（升级前收过的上报升级后重发仍认作重放）；
// 带编号时摘要 = SHA-256(0x01 | 每条 40 字节 | 组 16 字节 | 编号 8 字节)，开头的域标记让两种编码拼不出同一串输入
// （审查构造过不带标记时 6 条不带编号与 5 条带编号的上报摘要相同）；组与编号都进摘要；编号 0 的条目组规整成零值；
// 留档只在编号非 0 时带组与编号。
func TestCanonicalTrafficChainMember(t *testing.T) {
	plain := []TrafficEntry{{NodeID: tid(1), UID: 3, Upload: 7, Download: 1}, {NodeID: tid(1), UID: 3, Upload: 2}}
	_, got := canonicalTraffic(plain)
	h := sha256.New()
	for _, e := range []TrafficEntry{plain[1], plain[0]} { // 规范顺序：同节点同 uid 按上行
		var b [40]byte
		copy(b[:16], e.NodeID[:])
		binary.BigEndian.PutUint64(b[16:24], uint64(e.UID))
		binary.BigEndian.PutUint64(b[24:32], e.Upload)
		binary.BigEndian.PutUint64(b[32:40], e.Download)
		h.Write(b[:])
	}
	if want := h.Sum(nil); string(got[:]) != string(want) {
		t.Fatal("不带编号的上报摘要应与旧算法一致")
	}
	// 编号 0 的条目带了组也规整掉，摘要不变
	stray := append([]TrafficEntry(nil), plain...)
	stray[0].ChainGroup = tid(50)
	if _, d := canonicalTraffic(stray); d != got {
		t.Fatal("编号 0 的组不该进摘要")
	}

	g1, g2 := tid(40), tid(41)
	coded := append([]TrafficEntry(nil), plain...)
	coded[0].ChainGroup, coded[0].ChainCode = g1, 2
	sorted, d2 := canonicalTraffic(coded)
	h = sha256.New()
	h.Write([]byte{0x01})
	for _, e := range sorted {
		var b [64]byte
		copy(b[:16], e.NodeID[:])
		binary.BigEndian.PutUint64(b[16:24], uint64(e.UID))
		binary.BigEndian.PutUint64(b[24:32], e.Upload)
		binary.BigEndian.PutUint64(b[32:40], e.Download)
		copy(b[40:56], e.ChainGroup[:])
		binary.BigEndian.PutUint64(b[56:64], uint64(e.ChainCode))
		h.Write(b[:])
	}
	if want := h.Sum(nil); string(d2[:]) != string(want) {
		t.Fatal("带编号的摘要应以域标记 0x01 开头、每条 64 字节")
	}
	coded[0].ChainCode = 5
	_, d5 := canonicalTraffic(coded)
	coded[0].ChainGroup, coded[0].ChainCode = g2, 2
	_, dg := canonicalTraffic(coded)
	if d2 == got || d2 == d5 || d2 == dg {
		t.Fatal("成员组与编号都应进摘要")
	}
	if sorted[0].ChainCode != 0 || sorted[1].ChainCode != 2 {
		t.Fatalf("同 (节点, uid) 应按成员排在上下行之前：%+v", sorted)
	}
	j, err := archiveJSON(sorted)
	if err != nil || strings.Count(j, `"chain_code":2`) != 1 || strings.Count(j, "chain_code") != 1 ||
		strings.Count(j, `"chain_group":"`+g1.String()+`"`) != 1 || strings.Count(j, "chain_group") != 1 {
		t.Fatalf("留档只在编号非 0 时带组与编号：%s %v", j, err)
	}
}

// 成员倍率：编号非 0 的键按 节点倍率 × factors[节点][(组, 编号)] 折算，每键截断一次；编号 0 不乘；
// 编号查不到按 1；同一成员挂在别的入口名下不认；同编号不同组（删组重建）不串；同一 (节点, 订阅) 的各成员在小时汇总里合成一行。
func TestTallyTrafficChainFactors(t *testing.T) {
	n1, n2 := tid(1), tid(2)
	g1, g2, gOld := tid(40), tid(41), tid(42)
	rates := map[uuid.UUID]decimal.Decimal{n1: decimal.RequireFromString("1.5"), n2: decimal.RequireFromString("1")}
	factors := ChainFactors{
		n1: {{Group: g1, Code: 2}: decimal.RequireFromString("0.5")},
		n2: {{Group: g2, Code: 2}: decimal.RequireFromString("3"), {Code: 0}: decimal.RequireFromString("9")},
	}
	m := fakeMembers{{NodeID: n1, UID: 10}: true, {NodeID: n2, UID: 10}: true}
	tl := tallyTraffic([]TrafficEntry{
		{NodeID: n1, UID: 10, Upload: 100},                               // 100 × 1.5 = 150
		{NodeID: n1, UID: 10, ChainGroup: g1, ChainCode: 2, Upload: 3},   // 3 × 0.75 = 2.25 → 2
		{NodeID: n1, UID: 10, ChainGroup: g1, ChainCode: 2, Download: 3}, // 同键合并：6 × 0.75 = 4.5 → 4
		{NodeID: n1, UID: 10, ChainGroup: g1, ChainCode: 7, Upload: 10},  // 查不到：10 × 1.5 = 15
		{NodeID: n1, UID: 10, ChainGroup: g2, ChainCode: 2, Upload: 20},  // g2 挂在 n2 名下，n1 报它不认：20 × 1.5 = 30
		{NodeID: n2, UID: 10, Upload: 10},                                // 编号 0 不乘（哪怕 factors 里有零值成员）：10
		{NodeID: n2, UID: 10, ChainGroup: g2, ChainCode: 2, Upload: 10},  // n2 的成员倍率 3：30
		{NodeID: n2, UID: 10, ChainGroup: gOld, ChainCode: 2, Upload: 7}, // 同编号的旧组（已删）：7 × 1 = 7
	}, rates, factors, m, nil)
	want := map[trafficKey]int64{
		{NodeID: n1, UID: 10}: 150, {NodeID: n1, UID: 10, Member: ChainMember{g1, 2}}: 4, {NodeID: n1, UID: 10, Member: ChainMember{g1, 7}}: 15,
		{NodeID: n1, UID: 10, Member: ChainMember{g2, 2}}: 30,
		{NodeID: n2, UID: 10}:                             10, {NodeID: n2, UID: 10, Member: ChainMember{g2, 2}}: 30, {NodeID: n2, UID: 10, Member: ChainMember{gOld, 2}}: 7,
	}
	if len(tl.Users) != len(want) {
		t.Fatalf("Users %v", tl.Users)
	}
	for k, b := range want {
		if u := tl.Users[k]; u == nil || u.Billed != b {
			t.Fatalf("%+v 计费 %+v，应为 %d", k, u, b)
		}
	}
	var charged int64
	for _, c := range tl.charges() {
		charged += c.Bytes
	}
	if charged != 246 {
		t.Fatalf("扣量合计 %d，应为 246", charged)
	}
	sub := tid(100)
	nodes, users := tl.hourlyRows(map[int64]uuid.UUID{10: sub})
	if len(users) != 2 || users[0].NodeID != n1 || users[0].Billed != 199 || users[0].Upload != 133 || users[0].Download != 3 ||
		users[1].NodeID != n2 || users[1].Billed != 47 {
		t.Fatalf("用户行应每 (节点, 订阅) 一行：%+v", users)
	}
	if len(nodes) != 2 || nodes[0].Billed != 199 || nodes[1].Billed != 47 {
		t.Fatalf("节点行 %+v", nodes)
	}
}

func TestBilledBytes(t *testing.T) {
	for _, c := range []struct {
		bytes int64
		rate  string
		want  int64
	}{
		{100, "0", 0},
		{100, "1", 100},
		{3, "1.5", 4},
		{99, "0.01", 0},
		{1000, "2.33", 2330},
		{100, "-1", 0},
		{0, "1", 0},
		{math.MaxInt64, "2", math.MaxInt64},
	} {
		if got := billedBytes(c.bytes, decimal.RequireFromString(c.rate)); got != c.want {
			t.Errorf("billedBytes(%d, %s) = %d，期望 %d", c.bytes, c.rate, got, c.want)
		}
	}
}

func TestTallyTraffic(t *testing.T) {
	n1, n2, nx := tid(1), tid(2), tid(9)
	rates := map[uuid.UUID]decimal.Decimal{n1: decimal.RequireFromString("1"), n2: decimal.RequireFromString("1.5")}
	m := fakeMembers{{NodeID: n1, UID: 10}: true, {NodeID: n2, UID: 10}: true, {NodeID: n1, UID: 11}: true}
	entries := []TrafficEntry{
		{NodeID: n1, UID: 10, Upload: 100, Download: 200},
		{NodeID: n2, UID: 10, Upload: 1, Download: 0},
		{NodeID: n2, UID: 10, Upload: 0, Download: 1},           // 同一 (节点, uid) 合并：2 字节 × 1.5 = 3
		{NodeID: n2, UID: 11, Upload: 10, Download: 0},          // 名单外
		{NodeID: nx, UID: 10, Upload: 5, Download: 5},           // 节点不在这台服务器
		{NodeID: n1, UID: 0, Upload: 1, Download: 1},            // uid 非正
		{NodeID: n1, UID: -3, Upload: 1, Download: 1},           // uid 非正
		{NodeID: n1, UID: 11, Upload: maxTrafficEntryBytes + 1}, // 超上限
		{NodeID: n1, UID: 11, Upload: 0, Download: 0},           // 名单内但没有字节
	}
	tl := tallyTraffic(entries, rates, nil, m, nil)
	if tl.Invalid != 4 || tl.Unlisted != 1 {
		t.Fatalf("Invalid=%d Unlisted=%d", tl.Invalid, tl.Unlisted)
	}
	if tl.Upload != 111 || tl.Download != 201 {
		t.Fatalf("合计 %d/%d", tl.Upload, tl.Download)
	}
	if n := tl.Nodes[n2]; n == nil || n.Upload != 11 || n.Download != 1 {
		t.Fatalf("n2 合计 %+v", tl.Nodes[n2])
	}
	if _, ok := tl.Nodes[nx]; ok {
		t.Fatal("别的服务器的节点不该有合计")
	}
	if len(tl.Users) != 2 {
		t.Fatalf("Users %v", tl.Users)
	}
	if u := tl.Users[trafficKey{NodeID: n2, UID: 10}]; u == nil || u.Billed != 3 {
		t.Fatalf("(n2,10) 应合并后折算一次得 3：%+v", u)
	}
	if u := tl.Users[trafficKey{NodeID: n1, UID: 10}]; u == nil || u.Billed != 300 {
		t.Fatalf("(n1,10) %+v", u)
	}

	ch := tl.charges()
	if len(ch) != 2 || ch[0].UID != 10 || ch[0].Bytes != 300 || ch[1].Bytes != 3 {
		t.Fatalf("charges %v", ch)
	}

	sub10 := tid(100)
	nodes, users := tl.hourlyRows(map[int64]uuid.UUID{10: sub10})
	if len(users) != 2 || users[0].NodeID != n1 || users[0].SubscriptionID != sub10 || users[1].Billed != 3 {
		t.Fatalf("用户行 %v", users)
	}
	if len(nodes) != 2 || nodes[0].NodeID != n1 || nodes[0].Billed != 300 || nodes[1].Billed != 3 || nodes[1].Upload != 11 {
		t.Fatalf("节点行 %v", nodes)
	}

	// 找不到订阅的 uid：用户行不出，节点的计费不含它；三项全 0 的节点不出
	nodes, users = tl.hourlyRows(map[int64]uuid.UUID{})
	if len(users) != 0 || nodes[0].Billed != 0 || nodes[0].Upload != 100 {
		t.Fatalf("没有订阅时 %v %v", nodes, users)
	}
	empty := tallyTraffic([]TrafficEntry{{NodeID: n1, UID: 10}}, rates, nil, m, nil)
	if nodes, _ := empty.hourlyRows(nil); len(nodes) != 0 {
		t.Fatalf("全 0 的节点不该出行：%v", nodes)
	}
}

func TestSatAdd(t *testing.T) {
	if satAdd(math.MaxInt64-1, 5) != math.MaxInt64 || satAdd(2, 3) != 5 {
		t.Fatal("satAdd")
	}
}

// 同一 (节点, uid) 拆成多条、每条都在单条上限内，合并后超限：整键不计费、记一次不合规。
func TestTallyTrafficMergedCap(t *testing.T) {
	n1 := tid(1)
	rates := map[uuid.UUID]decimal.Decimal{n1: decimal.RequireFromString("1")}
	m := fakeMembers{{NodeID: n1, UID: 10}: true, {NodeID: n1, UID: 11}: true}
	half := maxTrafficEntryBytes/2 + 1
	tl := tallyTraffic([]TrafficEntry{
		{NodeID: n1, UID: 10, Upload: half},
		{NodeID: n1, UID: 10, Upload: half},
		{NodeID: n1, UID: 11, Download: 5},
	}, rates, nil, m, nil)
	if tl.Invalid != 1 {
		t.Fatalf("Invalid=%d，应为 1", tl.Invalid)
	}
	if _, ok := tl.Users[trafficKey{NodeID: n1, UID: 10}]; ok {
		t.Fatal("合并超限的键不应计费")
	}
	if u := tl.Users[trafficKey{NodeID: n1, UID: 11}]; u == nil || u.Billed != 5 {
		t.Fatalf("正常的键照扣：%+v", u)
	}
}

// 按服务器换代理身份的宽限期里一份订阅有两个用户号：两个号各在上限内、合计超限，整份不计费；
// 合计在上限内照扣；别的订阅的号不并进来。
func TestTallyTrafficCapAcrossGraceUIDs(t *testing.T) {
	n1, sub, other := tid(1), tid(50), tid(51)
	rates := map[uuid.UUID]decimal.Decimal{n1: decimal.RequireFromString("1")}
	m := fakeMembers{{NodeID: n1, UID: 10}: true, {NodeID: n1, UID: 20}: true, {NodeID: n1, UID: 11}: true}
	owners := map[int64]uuid.UUID{10: sub, 20: sub, 11: other}
	half := maxTrafficEntryBytes/2 + 1
	over := tallyTraffic([]TrafficEntry{
		{NodeID: n1, UID: 10, Upload: half},
		{NodeID: n1, UID: 20, Upload: half},
		{NodeID: n1, UID: 11, Upload: half},
	}, rates, nil, m, owners)
	if over.Invalid != 1 || over.Users[trafficKey{NodeID: n1, UID: 10}] != nil || over.Users[trafficKey{NodeID: n1, UID: 20}] != nil {
		t.Fatalf("两个号合计超限应整份不计费：Invalid=%d %+v", over.Invalid, over.Users)
	}
	if u := over.Users[trafficKey{NodeID: n1, UID: 11}]; u == nil || u.Billed != int64(half) {
		t.Fatalf("别的订阅照扣：%+v", u)
	}
	under := tallyTraffic([]TrafficEntry{
		{NodeID: n1, UID: 10, Upload: half - 2},
		{NodeID: n1, UID: 20, Upload: half - 2},
	}, rates, nil, m, owners)
	if under.Invalid != 0 || len(under.Users) != 2 {
		t.Fatalf("合计在上限内应照扣：Invalid=%d %+v", under.Invalid, under.Users)
	}
}

// 同一 (节点, uid) 拆成两个成员、每个都恰好在单条上限上：跨成员合计超限，这个用户在这个节点上整个不计费、记一次不合规；
// 别的用户照扣。
func TestTallyTrafficCapAcrossChainMembers(t *testing.T) {
	n1, g := tid(1), tid(40)
	rates := map[uuid.UUID]decimal.Decimal{n1: decimal.RequireFromString("1")}
	m := fakeMembers{{NodeID: n1, UID: 10}: true, {NodeID: n1, UID: 11}: true}
	tl := tallyTraffic([]TrafficEntry{
		{NodeID: n1, UID: 10, ChainGroup: g, ChainCode: 1, Upload: maxTrafficEntryBytes},
		{NodeID: n1, UID: 10, ChainGroup: g, ChainCode: 2, Upload: maxTrafficEntryBytes},
		{NodeID: n1, UID: 10, Download: 3},
		{NodeID: n1, UID: 11, ChainGroup: g, ChainCode: 1, Upload: maxTrafficEntryBytes},
	}, rates, nil, m, nil)
	if tl.Invalid != 1 {
		t.Fatalf("Invalid=%d，应为 1", tl.Invalid)
	}
	for k := range tl.Users {
		if k.UID == 10 {
			t.Fatalf("跨成员合计超限的用户不应计费：%+v", tl.Users)
		}
	}
	if u := tl.Users[trafficKey{NodeID: n1, UID: 11, Member: ChainMember{g, 1}}]; u == nil || u.Billed != int64(maxTrafficEntryBytes) {
		t.Fatalf("没超限的照扣：%+v", u)
	}
}
