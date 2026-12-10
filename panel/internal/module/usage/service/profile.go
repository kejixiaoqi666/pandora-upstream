package service

// 节点侧使用与扫描的关联读（给后台防御中心的 IP 画像、账号画像和行为规则用）。
//
// 数据来源三处：在线设备每日历史（node_usage_daily，设备键只有 HMAC 摘要）、每订阅每节点每小时流量、
// 节点防御层的小时汇总（属 node，扫描类来源由调用方从 node 取来传进 RuleFacts）。它们之间靠设备键对上：拿一个明文 IP
// 现算设备键摘要，去在线历史里找哪些订阅用过它；反过来摘要不能还原成 IP，所以也不存在「由账号查出明文来源」的路径。

import (
	"context"
	"encoding/hex"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/usage/repo"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
)

const (
	// UsageMaxWindowDays 是单次读取的最大回看天数。
	UsageMaxWindowDays = 31
	// ScannerLinkDays 是扫描关联的回看天数（不超过防御小时汇总的保留期）：node 按它取扫描类来源，这里按它反查在线历史。
	ScannerLinkDays = 7
)

// usageLoc 是「一天」的口径：北京时间，和 guard 的每日拉取汇总一致。
var usageLoc = time.FixedZone("CST", 8*3600)

func usageDay(t time.Time) time.Time { return t.In(usageLoc) }

func clampDays(days int) int {
	if days < 1 {
		return 1
	}
	return min(days, UsageMaxWindowDays)
}

// deviceHash 算一个来源地址的设备键摘要（小写 hex）。
func (s *Service) deviceHash(a netip.Addr) (string, error) {
	if s.keys == nil {
		return "", errKeysMissing
	}
	return hex.EncodeToString(s.keys.HMAC(crypto.InfoHMACNodeDevice, []byte(DeviceKey(a)))), nil
}

// DeviceHolder 是一个来源地址的设备键在节点上被某订阅使用的合计。
type DeviceHolder struct {
	SubscriptionID uuid.UUID
	Nodes          int
	Days           int
	Hits           int
	First          time.Time
	Last           time.Time
}

// deviceHoldersChunk 是批量查共用订阅时一条语句带几个设备键。
const deviceHoldersChunk = 500

// DeviceHolderSubs 是 DeviceHolders 的批量版：一批来源地址近 days 天各被哪些订阅用过（去重，最近用的在前）。
// 无效地址、没人用过的地址不出现在结果里；每 deviceHoldersChunk 个地址一条语句。
func (s *Service) DeviceHolderSubs(ctx context.Context, ips []string, days int) (map[string][]uuid.UUID, error) {
	out := make(map[string][]uuid.UUID)
	byHash := make(map[string]string, len(ips))
	hashes := make([]string, 0, len(ips))
	for _, ip := range ips {
		a, err := netip.ParseAddr(strings.TrimSpace(ip))
		if err != nil {
			continue
		}
		h, err := s.deviceHash(a)
		if err != nil {
			return nil, err
		}
		if _, dup := byHash[h]; !dup {
			hashes = append(hashes, h)
		}
		byHash[h] = ip
	}
	since := usageDay(s.now().AddDate(0, 0, -(clampDays(days) - 1)))
	seen := make(map[string]map[uuid.UUID]bool)
	for start := 0; start < len(hashes); start += deviceHoldersChunk {
		end := min(start+deviceHoldersChunk, len(hashes))
		rows, err := s.repo.UsageHoldersByHash(ctx, hashes[start:end], since)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			ip, ok := byHash[r.IPHash]
			if !ok {
				continue
			}
			if seen[ip] == nil {
				seen[ip] = map[uuid.UUID]bool{}
			}
			if seen[ip][r.SubscriptionID] {
				continue
			}
			seen[ip][r.SubscriptionID] = true
			out[ip] = append(out[ip], r.SubscriptionID)
		}
	}
	return out, nil
}

// DeviceHolders 回答「这个来源地址近 days 天在节点上被哪些订阅用过」，最近用的在前。
// 来源不是有效地址时返回空。
func (s *Service) DeviceHolders(ctx context.Context, ip string, days int) ([]DeviceHolder, error) {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return nil, nil
	}
	h, err := s.deviceHash(a)
	if err != nil {
		return nil, err
	}
	days = clampDays(days)
	rows, err := s.repo.UsageHoldersByHash(ctx, []string{h}, usageDay(s.now().AddDate(0, 0, -(days-1))))
	if err != nil {
		return nil, err
	}
	out := make([]DeviceHolder, 0, len(rows))
	for _, r := range rows {
		out = append(out, DeviceHolder{SubscriptionID: r.SubscriptionID, Nodes: r.Nodes, Days: r.Days, Hits: r.Hits, First: r.First, Last: r.Last})
	}
	return out, nil
}

// UsageDay 是一个账号一天在节点上的合计。
type UsageDay struct {
	Day     time.Time
	Devices int
	Nodes   int
	Bytes   int64
}

// UsageNode 是一个账号在一个节点上的合计（节点名属 node，由调用方补）。
type UsageNode struct {
	NodeID  uuid.UUID
	Devices int
	Days    int
	Last    time.Time
	Bytes   int64
}

// AccountUsage 是一个账号（可有多个订阅）近 N 天在节点上的使用。
type AccountUsage struct {
	Days  []UsageDay
	Nodes []UsageNode
}

// AccountUsage 汇总订阅集合近 days 天的每日设备数、节点数、流量和各节点分布。流量按实际字节（未乘倍率）。
func (s *Service) AccountUsage(ctx context.Context, subIDs []uuid.UUID, days int) (AccountUsage, error) {
	out := AccountUsage{Days: []UsageDay{}, Nodes: []UsageNode{}}
	if len(subIDs) == 0 {
		return out, nil
	}
	days = clampDays(days)
	since := usageDay(s.now().AddDate(0, 0, -(days - 1)))
	sinceDay := time.Date(since.Year(), since.Month(), since.Day(), 0, 0, 0, 0, usageLoc)
	dayRows, err := s.repo.UsageDays(ctx, subIDs, sinceDay)
	if err != nil {
		return out, err
	}
	nodeRows, err := s.repo.UsageNodes(ctx, subIDs, sinceDay)
	if err != nil {
		return out, err
	}
	traffic, err := s.repo.UsageTraffic(ctx, subIDs, sinceDay)
	if err != nil {
		return out, err
	}
	dayBytes := map[string]int64{}
	nodeBytes := map[uuid.UUID]int64{}
	for _, t := range traffic {
		dayBytes[t.Day.Format("2006-01-02")] += t.Bytes
		nodeBytes[t.NodeID] += t.Bytes
	}
	seen := map[string]bool{}
	for _, r := range dayRows {
		k := r.Day.Format("2006-01-02")
		seen[k] = true
		out.Days = append(out.Days, UsageDay{Day: r.Day, Devices: r.Devices, Nodes: r.Nodes, Bytes: dayBytes[k]})
	}
	// 有流量但当天没有在线设备记录的日子（在线上报断档）也要列出来
	for k, b := range dayBytes {
		if seen[k] {
			continue
		}
		if d, err := time.ParseInLocation("2006-01-02", k, usageLoc); err == nil {
			out.Days = append(out.Days, UsageDay{Day: d, Bytes: b})
		}
	}
	sort.Slice(out.Days, func(i, j int) bool { return out.Days[i].Day.Before(out.Days[j].Day) })
	for _, r := range nodeRows {
		out.Nodes = append(out.Nodes, UsageNode{NodeID: r.NodeID, Devices: r.Devices, Days: r.Days, Last: r.Last, Bytes: nodeBytes[r.NodeID]})
	}
	return out, nil
}

// 行为规则用的阈值。
const (
	// 一天里不同设备键 ≥ ruleDevicesPerDay，且这样的天数 ≥ ruleDevicesDays，算「多设备」。
	// 设备键就是来源地址，手机在 Wi-Fi 与蜂窝网络间切换也会换，所以门槛放得高、分数低。
	ruleDevicesPerDay = 10
	ruleDevicesDays   = 2
	// 同一设备键被 ≥ ruleSharedAccounts 个不同订阅用过，算「设备被多个账号共用」。
	ruleSharedAccounts = 3
	// 规则回看天数。
	ruleWindowDays = 7
)

// ScannerLink 是账号的一个设备键同时被节点防御层标过扫描类信号。
type ScannerLink struct {
	SubscriptionID uuid.UUID
	Events         int64
	Scenarios      []int
	LastSeen       time.Time
}

// RuleFacts 是行为规则要用的节点侧事实，键是订阅 id（调用方再换成账号）。
type RuleFacts struct {
	// DeviceDays 是订阅一天不同设备键数达到门槛的天数，MaxDevices 是其中最大值
	DeviceDays map[uuid.UUID]int
	MaxDevices map[uuid.UUID]int
	// SharedWith 是订阅的设备键里被最多其他订阅共用的那个的「其他订阅数」
	SharedWith map[uuid.UUID]int
	Scanner    map[uuid.UUID]ScannerLink
	// SuppressedShared 是因多个订阅共用同一出口（≥3 个不同订阅）而整组抑制的扫描来源数
	SuppressedShared int
}

// ScannerSource 是节点防御层近 ScannerLinkDays 天看到过扫描类信号的来源（来源键：IPv4 地址或 IPv6 /64 前缀地址），由 node 给。
type ScannerSource struct {
	Source    string
	Events    int64
	Scenarios []int
	LastSeen  time.Time
}

// RuleFacts 一次算出近 7 天的节点侧规则事实：每订阅多设备天数、设备键共用、扫描关联（scanners 是 node 给的扫描类来源）。
// 读失败整体返回错误，由调用方决定跳过这一类规则。
func (s *Service) RuleFacts(ctx context.Context, scanners []ScannerSource) (RuleFacts, error) {
	out := RuleFacts{DeviceDays: map[uuid.UUID]int{}, MaxDevices: map[uuid.UUID]int{}, SharedWith: map[uuid.UUID]int{}, Scanner: map[uuid.UUID]ScannerLink{}}
	now := s.now()
	since := usageDay(now.AddDate(0, 0, -(ruleWindowDays - 1)))
	counts, err := s.repo.UsageDeviceCounts(ctx, since, ruleDevicesPerDay)
	if err != nil {
		return out, err
	}
	for _, c := range counts {
		out.DeviceDays[c.SubscriptionID]++
		out.MaxDevices[c.SubscriptionID] = max(out.MaxDevices[c.SubscriptionID], c.Devices)
	}
	for k, n := range out.DeviceDays {
		if n < ruleDevicesDays {
			delete(out.DeviceDays, k)
			delete(out.MaxDevices, k)
		}
	}
	shared, err := s.repo.UsageSharedHashes(ctx, since, ruleSharedAccounts)
	if err != nil {
		return out, err
	}
	for _, r := range shared {
		out.SharedWith[r.SubscriptionID] = max(out.SharedWith[r.SubscriptionID], r.Subs-1)
	}
	return out, s.scannerLinks(ctx, now, scanners, &out)
}

// scannerLinks 找「既被节点防御层标过扫描信号、又被某订阅当设备用过」的来源：
// 先过滤命中自有出口的扫描来源，再现算设备键摘要去在线历史里反查；同一设备键被 ≥3 个不同订阅持有（共用出口 / 中转）时
// 整组跳过不写入 out.Scanner 并累加 out.SuppressedShared，避免共用出口误伤正常用户。
func (s *Service) scannerLinks(ctx context.Context, now time.Time, srcs []ScannerSource, out *RuleFacts) error {
	bySource, hashes, err := prepareScannerHashes(ctx, srcs, s.deviceHash, s.classifier)
	if err != nil || len(hashes) == 0 {
		return err
	}
	holders, err := s.repo.UsageHoldersByHash(ctx, hashes, usageDay(now.AddDate(0, 0, -(ScannerLinkDays-1))))
	if err != nil {
		return err
	}
	applyScannerHolders(holders, bySource, out)
	return nil
}

func prepareScannerHashes(
	ctx context.Context,
	srcs []ScannerSource,
	hashFn func(netip.Addr) (string, error),
	classifier SourceClassifier,
) (map[string]ScannerSource, []string, error) {
	if len(srcs) == 0 {
		return nil, nil, nil
	}
	type parsedScanner struct {
		addr netip.Addr
		src  ScannerSource
	}
	parsed := make([]parsedScanner, 0, len(srcs))
	var uniqueAddrs []netip.Addr
	seenAddr := make(map[netip.Addr]bool, len(srcs))
	for _, sr := range srcs {
		a, err := parseScannerAddr(sr.Source)
		if err != nil {
			continue
		}
		parsed = append(parsed, parsedScanner{addr: a, src: sr})
		if !seenAddr[a] {
			seenAddr[a] = true
			uniqueAddrs = append(uniqueAddrs, a)
		}
	}
	if len(parsed) == 0 {
		return nil, nil, nil
	}
	var ownMap map[netip.Addr]bool
	if classifier != nil {
		var err error
		ownMap, err = classifier.OwnAddrs(ctx, uniqueAddrs)
		if err != nil {
			return nil, nil, err
		}
	}
	bySource := make(map[string]ScannerSource, len(parsed))
	hashes := make([]string, 0, len(parsed))
	for _, p := range parsed {
		if ownMap[p.addr] {
			continue
		}
		h, err := hashFn(p.addr)
		if err != nil {
			return nil, nil, err
		}
		if prev, dup := bySource[h]; !dup {
			bySource[h] = p.src
			hashes = append(hashes, h)
		} else if p.src.Events > prev.Events {
			bySource[h] = p.src
		}
	}
	return bySource, hashes, nil
}

func parseScannerAddr(raw string) (netip.Addr, error) {
	s := strings.TrimSpace(raw)
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Unmap().WithZone(""), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Addr{}, err
	}
	return p.Addr().Unmap().WithZone(""), nil
}

func applyScannerHolders(holders []repo.UsageHolder, bySource map[string]ScannerSource, out *RuleFacts) {
	if len(holders) == 0 {
		return
	}
	subsByHash := make(map[string]map[uuid.UUID]struct{}, len(bySource))
	for _, h := range holders {
		set := subsByHash[h.IPHash]
		if set == nil {
			set = map[uuid.UUID]struct{}{}
			subsByHash[h.IPHash] = set
		}
		set[h.SubscriptionID] = struct{}{}
	}
	suppressed := make(map[string]bool)
	for ipHash, set := range subsByHash {
		if len(set) >= ruleSharedAccounts {
			suppressed[ipHash] = true
			out.SuppressedShared++
		}
	}
	for _, h := range holders {
		if suppressed[h.IPHash] {
			continue
		}
		sr, ok := bySource[h.IPHash]
		if !ok {
			continue
		}
		link := out.Scanner[h.SubscriptionID]
		if sr.Events < link.Events {
			continue // 同一订阅有多个扫描来源时留事件最多的一个
		}
		out.Scanner[h.SubscriptionID] = ScannerLink{
			SubscriptionID: h.SubscriptionID,
			Events:         sr.Events,
			Scenarios:      sr.Scenarios,
			LastSeen:       sr.LastSeen,
		}
	}
}
