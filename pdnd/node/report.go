package node

import (
	"math"
	"sort"
	"time"

	"github.com/google/uuid"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	"github.com/aegispanel/nodeagent/core"
)

// 流量上报不丢。
//
// 内核的 GetTraffic 取出即清零，取出来的流量在面板确认落库之前只在 trafficBuffer 里：
//
//   - 一份报告含这台服务器各节点的条目，按 (节点, uid, 入口链式成员) 合并。
//   - inflight 是已经发出、还没收到 TrafficAck 的那一份，收到 ack 才丢。期间每个上报节拍、
//     每次新流的 Welcome 都原样重发（同一 report_id、同样内容）：面板可能已经落库、只是 ack
//     丢在断开的流上，原样重发才能让面板按 report_id 去重；把它和新流量合并成另一份，
//     面板就分不出来，只能重复计费。
//   - 一份至多 maxTrafficEntriesPerReport 条；多出来的留在 pending，上一份确认后再封下一份。
//   - pending 是还没封的流量，按 (节点, uid, 成员) 累加（上行、下行分别累加），所以面板不可达多久
//     内存都只随用户数增长、不随断线时长增长。inflight 确认之后，pending 立刻封成下一份发出。
//   - 上限 maxBufferedTrafficUsers 条（inflight + pending）。超限时先丢最旧的 inflight；
//     没有 inflight 时丢新出现的 key。丢弃都计数、记 Error。
//   - inflight 封好超过 maxInflightAge（48 小时）还没确认也丢掉、计数、记 Error：面板的去重记录
//     最少留 3 天，再晚重发可能被当成新的一份重复扣量（宁少扣不多扣）。封好的时长按墙上时间与
//     单调时钟各量一遍，任一个到时限就丢（见 expired）。
//
// 普通缓冲只在内存里；跨进程移交的尾流量单独落盘，见 drain.go。

// maxBufferedTrafficUsers 是待报缓冲的条目上限（普通条目约 60 字节，带入口链式成员的组 ID 后约 120 字节，13 万条至多约 16MB）。
const maxBufferedTrafficUsers = 1 << 17

// maxTrafficEntriesPerReport 是一份流量报告的条目上限（每条至多约 120 字节，含 chain_group，5000 条约 600KB，远低于 gRPC 缺省 4MB 接收上限）。
const maxTrafficEntriesPerReport = 5000

// maxInflightAge 是一份流量报告封好之后最多重发多久。面板按 report_id 去重，去重行（node_traffic_report_keys）
// 留 3 天（库函数 purge_node_traffic_report_keys 写死）；超过这个时长还没确认就丢掉、
// 记 Error，不再重发：去重行可能已清，再发就是同一份流量扣第二次（宁少扣不多扣，用户 2026-12-01 定）。
// 要低于面板的 3 天下限并留出余量，改它要对照面板的下限。
const maxInflightAge = 48 * time.Hour

// maxOnlineEntriesPerMessage 是一条 OnlineIPs 消息里的条目上限，超了分多条发。
const maxOnlineEntriesPerMessage = 5000

// trafficKey 是待报合并的键：节点、uid、入口链式成员（组 ID 与编号，普通账号为空与 0；面板按成员倍率计费，不能合到一起）。
// 成员取线格式的值（chainWire）：seal 按封好的条目删键，键与条目必须是同一个值，越界的编号才删得掉。
type trafficKey struct {
	node  string
	uid   int64
	group string
	chain uint32
}

type sealedReport struct {
	id      string
	entries []*nodev1.TrafficEntry
	// sealedWall 是封好时的墙上时间（已去掉单调钟读数），sealedMono 是封好时的单调时钟读数，见 expired。
	sealedWall time.Time
	sealedMono time.Duration
}

type trafficBuffer struct {
	inflight *sealedReport
	pending  map[trafficKey]*nodev1.TrafficEntry
	// droppedReports / droppedBytes 累计因超限丢掉的份数与字节。
	droppedReports int
	droppedBytes   int64
}

func (b *trafficBuffer) size() int {
	n := len(b.pending)
	if b.inflight != nil {
		n += len(b.inflight.entries)
	}
	return n
}

func (b *trafficBuffer) empty() bool { return b.size() == 0 }

// add 把内核取出的增量按 (节点, uid, 成员) 合并进 pending，返回因超限丢掉的字节数。
func (b *trafficBuffer) add(nodeID string, traffic []core.UserTraffic) (dropped int64) {
	return b.addLimited(nodeID, traffic, maxBufferedTrafficUsers)
}

func (b *trafficBuffer) addLimited(nodeID string, traffic []core.UserTraffic, limit int) (dropped int64) {
	if b.pending == nil {
		b.pending = make(map[trafficKey]*nodev1.TrafficEntry)
	}
	for _, t := range traffic {
		up, down := nonNegative(t.Upload), nonNegative(t.Download)
		if up == 0 && down == 0 {
			continue
		}
		group, code := chainWire(t)
		k := trafficKey{node: nodeID, uid: t.ID, group: group, chain: code}
		cur, exists := b.pending[k]
		if !exists && b.size() >= limit {
			if b.inflight != nil {
				dropped += b.dropInflight()
			} else {
				b.droppedBytes += int64(up + down)
				dropped += int64(up + down)
				continue
			}
		}
		if !exists {
			cur = &nodev1.TrafficEntry{NodeId: nodeID, Uid: t.ID, ChainCode: code, ChainGroup: group}
			b.pending[k] = cur
		}
		cur.Upload += up
		cur.Download += down
	}
	return dropped
}

// chainWire 把流量的入口链式成员换成线格式：编号是 uint32，非正数（普通账号）或越界为 0，编号为 0 时不带组。
func chainWire(t core.UserTraffic) (string, uint32) {
	if t.ChainCode <= 0 || int64(t.ChainCode) > math.MaxUint32 {
		return "", 0
	}
	return t.ChainGroup, uint32(t.ChainCode)
}

func nonNegative(v int64) uint64 {
	if v < 0 {
		return 0
	}
	return uint64(v)
}

// dropInflight 丢掉 inflight 并计数，返回丢掉的字节数。
func (b *trafficBuffer) dropInflight() int64 {
	if b.inflight == nil {
		return 0
	}
	bytes := entriesBytes(b.inflight.entries)
	b.droppedReports++
	b.droppedBytes += bytes
	b.inflight = nil
	return bytes
}

// seal 在没有 inflight 时把 pending 封成新的一份，带新的 report_id。
// 条目按 (节点, uid, 成员组, 成员编号) 排序，同一份重发时内容逐字节一致。一份至多 maxTrafficEntriesPerReport 条，
// 剩下的留在 pending，等这一份的 ack 之后再封下一份（一份太大会超过 gRPC 的接收上限被拒，
// 原样重发就会死循环）。
func (b *trafficBuffer) seal(wall time.Time, mono time.Duration) {
	if b.inflight != nil || len(b.pending) == 0 {
		return
	}
	all := b.sortedEntries()
	out := all[:min(len(all), maxTrafficEntriesPerReport)]
	for _, e := range out {
		delete(b.pending, trafficKey{node: e.NodeId, uid: e.Uid, group: e.ChainGroup, chain: e.ChainCode})
	}
	b.inflight = &sealedReport{id: uuid.NewString(), entries: out, sealedWall: wall.Round(0), sealedMono: mono}
}

func (b *trafficBuffer) sortedEntries() []*nodev1.TrafficEntry {
	all := make([]*nodev1.TrafficEntry, 0, len(b.pending))
	for _, e := range b.pending {
		all = append(all, e)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].NodeId != all[j].NodeId {
			return all[i].NodeId < all[j].NodeId
		}
		if all[i].Uid != all[j].Uid {
			return all[i].Uid < all[j].Uid
		}
		if all[i].ChainGroup != all[j].ChainGroup {
			return all[i].ChainGroup < all[j].ChainGroup
		}
		return all[i].ChainCode < all[j].ChainCode
	})
	return all
}

// expired 判断 inflight 封好是否已满时限 age：墙上时间与单调时钟各量一遍，任一个到了就算到期。
// 两把尺子各防一种情况，少一把都会让早该丢的报告接着重发、在面板去重行清掉之后被扣第二次：
//   - 单调时钟在 VM 挂起期间不走（Linux 的 CLOCK_MONOTONIC），挂起几天再恢复只量得出挂起前后的几分钟，
//     墙上时间才量得出来；面板的去重行也按墙上时间清。
//   - 墙上时间会被回拨（手工改时间、NTP 大步校正）：封好 80 小时后墙钟回拨 40 小时，墙上时间只量出 40 小时，
//     单调时钟不受影响。
//
// 两把尺子都量不出的（墙钟先往回拨、单调时钟又停过；面板时钟往前跳，两边时钟任意错乱）靠有限的去重期兜不住，
// 是已知边界，见 .agents/rules/module-usage.md。
// 时限 age 由调用方给：流量报告是 maxInflightAge，审计上报（audit_report.go）是 auditMaxInflightAge。
func (in *sealedReport) expired(wall time.Time, mono, age time.Duration) bool {
	return wall.Round(0).Sub(in.sealedWall) >= age || mono-in.sealedMono >= age
}

// bytes 是缓冲里 inflight 与 pending 的字节合计（日志用）。
func (b *trafficBuffer) bytes() int64 {
	var n int64
	if b.inflight != nil {
		n += entriesBytes(b.inflight.entries)
	}
	for _, e := range b.pending {
		n += int64(e.Upload + e.Download)
	}
	return n
}

func entriesBytes(entries []*nodev1.TrafficEntry) (n int64) {
	for _, e := range entries {
		n += int64(e.Upload + e.Download)
	}
	return n
}

// report 是上报节拍：取各入站的流量并交给面板，报在线地址，顺手把名单落盘。
func (s *Server) report() {
	for _, id := range s.order {
		if n := s.nodes[id]; n != nil && n.started {
			s.collectNodeTraffic(n)
			s.collectNodeAudit(n)
		}
	}
	s.flushTraffic()
	s.FlushDrain()
	s.reportOnline()
	s.reportDefense()
	s.reportAccess()
	s.reportAudit()
	s.flushUsersCache()
}

// collectNodeTraffic 从内核取出该入站的增量并入待报缓冲（删入站前也要调一次，最后一轮不能丢）。
func (s *Server) collectNodeTraffic(n *Node) {
	traffic, err := s.kernel.GetTraffic(n.tag)
	if err != nil {
		n.log.Error("读取流量失败", "err", err)
		return
	}
	s.bufferTraffic(n.id, traffic)
}

func (s *Server) bufferTraffic(nodeID string, traffic []core.UserTraffic) {
	if dropped := s.traffic.add(nodeID, traffic); dropped > 0 {
		s.log.Error("待报流量超过缓冲上限，已丢弃最旧的一批", "字节", dropped,
			"累计丢弃份数", s.traffic.droppedReports, "累计丢弃字节", s.traffic.droppedBytes)
	}
}

// flushTraffic 把待报缓冲交给面板：有 inflight 就原样重发，没有就封一份新的发出。
// 没连着或发送队列满就留在缓冲里，等下一个节拍或下一条流的 Welcome。
// inflight 封好超过 maxInflightAge 还没确认就丢掉、记 Error，不再重发（见 maxInflightAge 与 expired）。
func (s *Server) flushTraffic() {
	if !s.connected || s.link == nil {
		return
	}
	wall, mono := s.clock(), s.mono()
	if in := s.traffic.inflight; in != nil && in.expired(wall, mono, maxInflightAge) {
		id, entries := in.id, len(in.entries)
		bytes := s.traffic.dropInflight()
		s.log.Error("流量报告封好超过时限仍未确认，已丢弃不再重发（面板的去重记录可能已清，重发会重复扣量）",
			"report_id", id, "条目", entries, "字节", bytes, "时限", maxInflightAge,
			"累计丢弃份数", s.traffic.droppedReports, "累计丢弃字节", s.traffic.droppedBytes)
	}
	s.traffic.seal(wall, mono)
	sealed := s.traffic.inflight
	if sealed == nil {
		return
	}
	if !s.link.SendTraffic(&nodev1.TrafficReport{ReportId: sealed.id, Entries: sealed.entries}) {
		s.log.Debug("流量上报没发出去，留待重发", "report_id", sealed.id, "条目", len(sealed.entries))
	}
}

// onTrafficAck：面板已落库这一份。丢掉 inflight，pending 有东西就立刻封下一份发出。
func (s *Server) onTrafficAck(reportID string) {
	if s.drain.in != nil && s.drain.in.id == reportID {
		// 正常传输时等下一个上报节拍，不因 ACK 触发持续写盘。
		more := len(s.drain.rows) == 0 || len(s.drain.rows) == maxTrafficEntriesPerReport || s.drain.stopping
		if s.removeDrain() {
			if more {
				s.FlushDrain()
			}
		}
		return
	}
	if s.traffic.inflight == nil || s.traffic.inflight.id != reportID {
		s.log.Debug("收到对不上的流量回执，忽略", "report_id", reportID)
		return
	}
	s.traffic.inflight = nil
	if len(s.traffic.pending) > 0 {
		s.flushTraffic()
	}
}

// reportOnline 报各节点各用户的在线来源地址。设备键口径（IPv4 按地址、IPv6 按 /64）由内核保证，
// 这里原样转发；不留缓冲，没连着就跳过（下个节拍是新的快照）。
func (s *Server) reportOnline() {
	if !s.connected || s.link == nil {
		return
	}
	var entries []*nodev1.OnlineEntry
	for _, id := range s.order {
		n := s.nodes[id]
		if n == nil || !n.started {
			continue
		}
		online := s.kernel.OnlineIPs(n.tag)
		uids := make([]int64, 0, len(online))
		for uid, ips := range online {
			if len(ips) > 0 {
				uids = append(uids, uid)
			}
		}
		sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
		for _, uid := range uids {
			entries = append(entries, &nodev1.OnlineEntry{NodeId: n.id, Uid: uid, Ips: online[uid]})
		}
	}
	for len(entries) > 0 {
		k := min(len(entries), maxOnlineEntriesPerMessage)
		if !s.link.SendOnline(&nodev1.OnlineIPs{Entries: entries[:k]}) {
			s.log.Debug("在线地址没发出去，等下个节拍")
			return
		}
		entries = entries[k:]
	}
}
