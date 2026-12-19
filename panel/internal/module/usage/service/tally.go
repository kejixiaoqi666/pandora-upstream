package service

// 流量上报的校验、分类与折算（纯函数，不碰库）。

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"sort"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/module/usage/repo"
)

// maxTrafficEntryBytes 是一条上报里单个用户单个方向的上限：链路 2 Gbps 跑满两个上报周期（120 秒）约 30 GB，超过的不可能来自正常节点。
const maxTrafficEntryBytes uint64 = 30_000_000_000

// maxTrafficReportEntries 是一份上报的条目上限（契约：节点端每份至多 5000 条）。超过的整份按不合规处理：
// 记 ERROR、照样回 ack、不入账；否则去重后的 uid 可能超出单条 SQL 的占位符上限，报错后节点无限重发。
const maxTrafficReportEntries = 5000

// ErrTrafficReportInvalid 是上报编号不合规（1–64 个 [A-Za-z0-9._:-]）或条目超过 maxTrafficReportEntries。只有节点端缺陷才会出现；
// 会话层按 ErrTrafficReportConflict 同样处理（记日志、回 ack、不入账），否则节点会原样重发、死循环。
var ErrTrafficReportInvalid = errors.New("usage: 流量上报编号不合规")

// validReportID 校验编号：1–64 个 [A-Za-z0-9._:-]（与迁移 00022 的 CHECK 相同）。
func validReportID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if !reportIDByte(id[i]) {
			return false
		}
	}
	return true
}

func reportIDByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == ':' || c == '-'
}

// compareEntry 是条目的规范顺序：NodeID 字节序、UID、ChainGroup 字节序、ChainCode、Upload、Download。
func compareEntry(a, b TrafficEntry) int {
	if c := bytes.Compare(a.NodeID[:], b.NodeID[:]); c != 0 {
		return c
	}
	switch {
	case a.UID != b.UID:
		return cmpOrder(a.UID < b.UID)
	case a.ChainGroup != b.ChainGroup:
		return bytes.Compare(a.ChainGroup[:], b.ChainGroup[:])
	case a.ChainCode != b.ChainCode:
		return cmpOrder(a.ChainCode < b.ChainCode)
	case a.Upload != b.Upload:
		return cmpOrder(a.Upload < b.Upload)
	case a.Download != b.Download:
		return cmpOrder(a.Download < b.Download)
	}
	return 0
}

func cmpOrder(less bool) int {
	if less {
		return -1
	}
	return 1
}

// digestChainMark 是带成员的摘要开头那 1 字节域标记。
const digestChainMark = 0x01

// canonicalTraffic 把条目按规范顺序排好（返回新切片，不改入参；编号为 0 的条目组规整成零值），并算内容摘要：
//   - 整份都没有成员编号非 0 的条目：SHA-256( 依次每条 NodeID 16 字节 | UID 大端 8 字节 | Upload 大端 8 字节 | Download 大端 8 字节 )，
//     与加成员之前逐字节一致，老节点、没有入口链式的上报升级前收过的，升级后重发仍认作重放；
//   - 否则：SHA-256( 域标记 0x01 | 依次每条上面 40 字节 | ChainGroup 16 字节 | ChainCode 大端 8 字节 )。
//
// 两种输入长度分别是 40 的倍数与 1 + 64 的倍数（奇偶不同），不会拼出同一串输入（审查构造过不带标记时的跨编码撞车）。
// 摘要与条目顺序无关：同一批条目重发时换了顺序也认作同一份。
func canonicalTraffic(entries []TrafficEntry) ([]TrafficEntry, [32]byte) {
	sorted := append([]TrafficEntry(nil), entries...)
	withCode := false
	for i := range sorted {
		if sorted[i].ChainCode == 0 {
			sorted[i].ChainGroup = uuid.Nil
		}
		withCode = withCode || sorted[i].ChainCode != 0
	}
	sort.SliceStable(sorted, func(i, j int) bool { return compareEntry(sorted[i], sorted[j]) < 0 })
	h := sha256.New()
	if withCode {
		h.Write([]byte{digestChainMark})
	}
	var buf [64]byte
	for _, e := range sorted {
		copy(buf[:16], e.NodeID[:])
		binary.BigEndian.PutUint64(buf[16:24], uint64(e.UID)) //nolint:gosec // 只取位模式算摘要，负数也确定
		binary.BigEndian.PutUint64(buf[24:32], e.Upload)
		binary.BigEndian.PutUint64(buf[32:40], e.Download)
		if !withCode {
			h.Write(buf[:40])
			continue
		}
		copy(buf[40:56], e.ChainGroup[:])
		binary.BigEndian.PutUint64(buf[56:64], uint64(e.ChainCode)) //nolint:gosec // 同上，只取位模式
		h.Write(buf[:])
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sorted, sum
}

// archivedEntry 是留档的一条（node_traffic_reports.entries 的元素）。
// 成员组与编号只在编号非 0 时写。
type archivedEntry struct {
	NodeID     uuid.UUID `json:"node_id"`
	UID        int64     `json:"uid"`
	ChainGroup string    `json:"chain_group,omitempty"`
	ChainCode  int       `json:"chain_code,omitempty"`
	Upload     uint64    `json:"upload"`
	Download   uint64    `json:"download"`
}

// archiveJSON 把排好的条目编成留档 JSON 数组（空切片编成 "[]"）。
func archiveJSON(entries []TrafficEntry) (string, error) {
	out := make([]archivedEntry, 0, len(entries))
	for _, e := range entries {
		a := archivedEntry{NodeID: e.NodeID, UID: e.UID, ChainCode: e.ChainCode, Upload: e.Upload, Download: e.Download}
		if e.ChainCode != 0 {
			a.ChainGroup = e.ChainGroup.String()
		}
		out = append(out, a)
	}
	b, err := json.Marshal(out)
	return string(b), err
}

// maxInt64Dec 是 int64 上限的 decimal 形式。
var maxInt64Dec = decimal.NewFromInt(math.MaxInt64)

// billedBytes 按节点倍率折算计费字节：bytes × rate 向零截断；rate <= 0 为 0；超过 int64 上限封顶。用 decimal，不用浮点。
func billedBytes(bytes int64, rate decimal.Decimal) int64 {
	if bytes <= 0 || !rate.IsPositive() {
		return 0
	}
	d := decimal.NewFromInt(bytes).Mul(rate).Truncate(0)
	if d.GreaterThan(maxInt64Dec) {
		return math.MaxInt64
	}
	return d.IntPart()
}

// satAdd 返回 a+b（都 >= 0），超过 math.MaxInt64 时封顶。
func satAdd(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// trafficKey 是一个节点上的一个用户，经入口链式成员别名走的按成员（组、编号）再分开（倍率不同）。
type trafficKey struct {
	NodeID uuid.UUID
	UID    int64
	Member ChainMember
}

// nodeUser 是一个节点上的一个用户（不分成员），单键上限按它合计判：用户号认得出订阅的按订阅算
// （按服务器换代理身份的宽限期里一份订阅有两个号），认不出的按号算。
type nodeUser struct {
	node uuid.UUID
	sub  uuid.UUID
	uid  int64
}

func capKey(node uuid.UUID, uid int64, owners map[int64]uuid.UUID) nodeUser {
	if sub, ok := owners[uid]; ok {
		return nodeUser{node: node, sub: sub}
	}
	return nodeUser{node: node, uid: uid}
}

// trafficUsage 是一个节点（或节点上一个用户）的实际字节与计费字节。
type trafficUsage struct {
	Upload, Download, Billed int64
}

// trafficTally 是一份上报分类后的结果。
type trafficTally struct {
	// Upload、Download 是合规条目（含名单外）的合计，饱和加法
	Upload, Download  int64
	Invalid, Unlisted int
	// Nodes 是合规条目按节点的合计（Billed 在 hourlyRows 里按已入账的用户行算）
	Nodes map[uuid.UUID]*trafficUsage
	// Users 是名单内、字节 > 0 的条目按 (节点, uid, 成员) 合并，Billed 已按节点倍率（× 成员倍率）折算
	Users map[trafficKey]*trafficUsage
}

// tallyTraffic 分类一份上报：
//   - 不合规（Invalid）：节点不在 rates 里（不属于这台服务器）、UID <= 0、任一方向超过 maxTrafficEntryBytes；
//   - 合规的计入合计与节点合计；其中 m.Has(NodeID, UID) 为假的算名单外（Unlisted），不计费；
//   - 名单内且字节 > 0 的按 (节点, uid, 成员) 合并，每个键按 billedBytes(上行 + 下行, 倍率) 折算一次。
//     倍率是节点倍率；编号非 0 且 factors[节点][(组, 编号)] 有值时再乘成员倍率，查不到（成员或组已删、老数据）按 1。
//   - 同一 (节点, 订阅) 跨成员、跨用户号合计任一方向超过 maxTrafficEntryBytes 的，这份订阅在这个节点上的全部键都不计费、记一次不合规；
//     owners 是 uid → 订阅（认不出的 uid 单独算）。
func tallyTraffic(entries []TrafficEntry, rates map[uuid.UUID]decimal.Decimal, factors ChainFactors, m Membership, owners map[int64]uuid.UUID) trafficTally {
	t := trafficTally{Nodes: map[uuid.UUID]*trafficUsage{}, Users: map[trafficKey]*trafficUsage{}}
	perUser := map[nodeUser]*trafficUsage{}
	for _, e := range entries {
		if _, ok := rates[e.NodeID]; !ok || e.UID <= 0 || e.Upload > maxTrafficEntryBytes || e.Download > maxTrafficEntryBytes {
			t.Invalid++
			continue
		}
		up, down := int64(e.Upload), int64(e.Download)
		t.Upload, t.Download = satAdd(t.Upload, up), satAdd(t.Download, down)
		n := t.Nodes[e.NodeID]
		if n == nil {
			n = &trafficUsage{}
			t.Nodes[e.NodeID] = n
		}
		n.Upload, n.Download = satAdd(n.Upload, up), satAdd(n.Download, down)
		if !m.Has(e.NodeID, e.UID) {
			t.Unlisted++
			continue
		}
		if up == 0 && down == 0 {
			continue
		}
		k := trafficKey{NodeID: e.NodeID, UID: e.UID}
		if e.ChainCode != 0 {
			k.Member = ChainMember{Group: e.ChainGroup, Code: e.ChainCode}
		}
		u := t.Users[k]
		if u == nil {
			u = &trafficUsage{}
			t.Users[k] = u
		}
		u.Upload, u.Download = satAdd(u.Upload, up), satAdd(u.Download, down)
		nu := capKey(e.NodeID, e.UID, owners)
		if perUser[nu] == nil {
			perUser[nu] = &trafficUsage{}
		}
		perUser[nu].Upload, perUser[nu].Download = satAdd(perUser[nu].Upload, up), satAdd(perUser[nu].Download, down)
	}
	over := map[nodeUser]bool{}
	for k, u := range t.Users {
		// 同一 (节点, 订阅) 拆成多条、多个成员或两个用户号可以绕过单条上限：合计后再判一次，超限的整个不计费、记一次不合规
		nu := capKey(k.NodeID, k.UID, owners)
		if tot := perUser[nu]; tot.Upload > int64(maxTrafficEntryBytes) || tot.Download > int64(maxTrafficEntryBytes) {
			delete(t.Users, k)
			if !over[nu] {
				over[nu] = true
				t.Invalid++
			}
			continue
		}
		rate := rates[k.NodeID]
		if f, ok := factors[k.NodeID][k.Member]; ok && k.Member.Code != 0 {
			rate = rate.Mul(f)
		}
		u.Billed = billedBytes(satAdd(u.Upload, u.Download), rate)
	}
	return t
}

// sortedUserKeys 按 (UID, NodeID 字节序, 成员组字节序, 成员编号) 排好 Users 的键。
func (t trafficTally) sortedUserKeys() []trafficKey {
	keys := make([]trafficKey, 0, len(t.Users))
	for k := range t.Users {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].UID != keys[j].UID {
			return keys[i].UID < keys[j].UID
		}
		if c := bytes.Compare(keys[i].NodeID[:], keys[j].NodeID[:]); c != 0 {
			return c < 0
		}
		if c := bytes.Compare(keys[i].Member.Group[:], keys[j].Member.Group[:]); c != 0 {
			return c < 0
		}
		return keys[i].Member.Code < keys[j].Member.Code
	})
	return keys
}

// charges 给 subscription 扣量：Users 的每个键一笔 {UID, Billed}（Billed 为 0 也给，好拿到 uid → 订阅的对应），
// 按 (UID, NodeID, 成员) 排序；同一 uid 的多笔由 ChargeTraffic 合并。
func (t trafficTally) charges() []subsvc.TrafficCharge {
	out := make([]subsvc.TrafficCharge, 0, len(t.Users))
	for _, k := range t.sortedUserKeys() {
		out = append(out, subsvc.TrafficCharge{UID: k.UID, NodeID: k.NodeID, Bytes: t.Users[k].Billed})
	}
	return out
}

// hourlyRows 生成两张小时汇总的增量；subs 是 ChargeTraffic 返回的 uid → 订阅。
// 用户行：Users 里 uid 在 subs 里的键，同一 (NodeID, SubscriptionID) 的各成员合成一行（同一语句里 ON CONFLICT
// 不能更新同一行两次），按 (NodeID, SubscriptionID) 字节序排序；
// 节点行：Nodes 的每个节点，Billed = 该节点已入账用户行的 Billed 之和，三项都为 0 的跳过，按 NodeID 字节序排序。
func (t trafficTally) hourlyRows(subs map[int64]uuid.UUID) ([]repo.NodeHourAdd, []repo.UserHourAdd) {
	billedByNode := map[uuid.UUID]int64{}
	type rowKey struct{ node, sub uuid.UUID }
	rowAt := map[rowKey]int{}
	users := make([]repo.UserHourAdd, 0, len(t.Users))
	for _, k := range t.sortedUserKeys() {
		subID, ok := subs[k.UID]
		if !ok {
			continue
		}
		u := t.Users[k]
		billedByNode[k.NodeID] = satAdd(billedByNode[k.NodeID], u.Billed)
		if i, ok := rowAt[rowKey{k.NodeID, subID}]; ok {
			r := &users[i]
			r.Upload, r.Download, r.Billed = satAdd(r.Upload, u.Upload), satAdd(r.Download, u.Download), satAdd(r.Billed, u.Billed)
			continue
		}
		rowAt[rowKey{k.NodeID, subID}] = len(users)
		users = append(users, repo.UserHourAdd{NodeID: k.NodeID, SubscriptionID: subID, Upload: u.Upload, Download: u.Download, Billed: u.Billed})
	}
	sort.Slice(users, func(i, j int) bool {
		if c := bytes.Compare(users[i].NodeID[:], users[j].NodeID[:]); c != 0 {
			return c < 0
		}
		return bytes.Compare(users[i].SubscriptionID[:], users[j].SubscriptionID[:]) < 0
	})
	nodes := make([]repo.NodeHourAdd, 0, len(t.Nodes))
	for id, n := range t.Nodes {
		row := repo.NodeHourAdd{NodeID: id, Upload: n.Upload, Download: n.Download, Billed: billedByNode[id]}
		if row.Upload == 0 && row.Download == 0 && row.Billed == 0 {
			continue
		}
		nodes = append(nodes, row)
	}
	sort.Slice(nodes, func(i, j int) bool { return bytes.Compare(nodes[i].NodeID[:], nodes[j].NodeID[:]) < 0 })
	return nodes, users
}
