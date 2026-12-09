package service

import (
	"context"
	"sort"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 节点侧事实：把节点防御层（谁在扫描、谁被封）和节点上的在线使用（账号用了哪些设备、哪些节点）接进画像与行为规则。
// 数据都在 node 模块，经 app 的适配器接进来；防御中心只读。可选端口：没装配时画像不带节点侧、节点类规则不跑，
// 所以不算 MissingPorts（单元测试和只装部分端口的环境也能起）。
//
// 隐私：节点上的设备键只有 HMAC 摘要。这里只有「给定一个明文 IP，查它的摘要被哪些账号用过」这一个方向，
// 没有「由账号取出它在节点上的明文来源」的路径。

// NodeSourceFacts 是一个来源地址在节点防御层的现状。
type NodeSourceFacts struct {
	IP       string
	Events   int64 // 近 30 天在节点上的探测事件数
	LastSeen *time.Time
	Blocked  bool // 现在有生效中的丢弃规则
	Level    int
	Band     string // 画像档位：low / watch / elevated / high / severe，空 = 没有画像
	Score    int
}

// NodeHolder 是用过某个来源地址的账号（经设备键摘要反查）。
type NodeHolder struct {
	UserID uuid.UUID
	Email  string
	Nodes  int
	Days   int
	Hits   int
	First  time.Time
	Last   time.Time
}

// NodeUsageDay 是账号一天在节点上的合计。
type NodeUsageDay struct {
	Day     string
	Devices int
	Nodes   int
	Bytes   int64
}

// NodeUsageNode 是账号在一个节点上的合计。
type NodeUsageNode struct {
	NodeID  uuid.UUID
	Name    string
	Devices int
	Days    int
	Last    time.Time
	Bytes   int64
}

// NodeUsage 是账号近 N 天在节点上的使用；Flagged 是账号的拉取来源里节点防御层有记录的那些。
type NodeUsage struct {
	Days    []NodeUsageDay
	Nodes   []NodeUsageNode
	Flagged []NodeSourceFacts
}

// NodeIPView 是 IP 画像的节点侧：这个来源在节点上被怎么判过，以及哪些账号的设备用过它。
type NodeIPView struct {
	Defense *NodeSourceFacts
	Holders []NodeHolder
}

// NodeRuleFact 是一个账号的节点侧规则事实（近 7 天）。
type NodeRuleFact struct {
	DeviceDays             int // 一天不同来源地址数达到门槛的天数
	MaxDevices             int
	SharedWith             int // 账号在节点上的来源地址被最多其他账号共用的数目
	ScannerEvents          int64
	ScannerScenarios       []int
	ScannerSuppressedCount int // 因命中自有或共用出口而被抑制的扫描关联条数（供 Guard v2 证据链展示）
	ActiveDays             int // 节点真实活跃消费天数（可选）
	CleanResMobNets        int // 排除自有/中转/机房后的家宽或移动子网数（可选）
}

// NodeSide 提供节点侧事实；node 经 app 的适配器满足。
type NodeSide interface {
	// SourceFacts 给一批来源地址取防御现状，没有记录的地址不在结果里。
	SourceFacts(ctx context.Context, ips []string) ([]NodeSourceFacts, error)
	// Holders 回答近 days 天哪些账号的设备用过这个来源地址；Email 由 guard 补。
	Holders(ctx context.Context, ip string, days int) ([]NodeHolder, error)
	// Usage 取账号近 days 天的节点使用（Flagged 由 guard 补）。
	Usage(ctx context.Context, userID uuid.UUID, days int) (NodeUsage, error)
	// RuleFacts 一次取全体账号的节点侧规则事实。
	RuleFacts(ctx context.Context) (map[uuid.UUID]NodeRuleFact, error)
}

// UseNodeSide 接上节点侧事实。
func (s *Service) UseNodeSide(n NodeSide) { s.node = n }

const (
	nodeHolderDays = 30
	nodeUsageDays  = 31
	nodeFlagTopIPs = 30 // 账号画像里最多拿多少个拉取来源去问节点防御层
)

// nodeIPOf 取 IP 画像的节点侧；任何一段读失败都只记警告、当作没有（画像是辅助信息，不该拖垮主流程）。
func (s *Service) nodeIPOf(ctx context.Context, ip string) *NodeIPView {
	if s.node == nil {
		return nil
	}
	v := &NodeIPView{Holders: []NodeHolder{}}
	if facts, err := s.node.SourceFacts(ctx, []string{ip}); err != nil {
		plog.From(ctx).Warn("IP 画像读节点防御现状失败", zap.Error(err))
	} else if len(facts) > 0 {
		v.Defense = &facts[0]
	}
	if hs, err := s.node.Holders(ctx, ip, nodeHolderDays); err != nil {
		plog.From(ctx).Warn("IP 画像反查节点使用账号失败", zap.Error(err))
	} else {
		ids := make([]uuid.UUID, 0, len(hs))
		for _, h := range hs {
			ids = append(ids, h.UserID)
		}
		emails := s.emailsOf(ctx, ids)
		for i := range hs {
			hs[i].Email = emails[hs[i].UserID]
		}
		v.Holders = hs
	}
	if v.Defense == nil && len(v.Holders) == 0 {
		return nil
	}
	return v
}

// nodeUsageOf 取账号画像的节点侧；ips 是账号的拉取来源（已按次数排序）。
func (s *Service) nodeUsageOf(ctx context.Context, userID uuid.UUID, ips []string) *NodeUsage {
	if s.node == nil {
		return nil
	}
	u, err := s.node.Usage(ctx, userID, nodeUsageDays)
	if err != nil {
		plog.From(ctx).Warn("账号画像读节点使用失败", zap.Error(err))
		return nil
	}
	u.Flagged = []NodeSourceFacts{}
	if len(ips) > nodeFlagTopIPs {
		ips = ips[:nodeFlagTopIPs]
	}
	if len(ips) > 0 {
		if facts, err := s.node.SourceFacts(ctx, ips); err != nil {
			plog.From(ctx).Warn("账号画像读来源的节点防御现状失败", zap.Error(err))
		} else {
			for _, f := range facts {
				if f.Events > 0 || f.Blocked {
					u.Flagged = append(u.Flagged, f)
				}
			}
			sort.SliceStable(u.Flagged, func(i, j int) bool {
				if u.Flagged[i].Blocked != u.Flagged[j].Blocked {
					return u.Flagged[i].Blocked
				}
				return u.Flagged[i].Events > u.Flagged[j].Events
			})
		}
	}
	return &u
}

// 节点侧规则编号。
const (
	RuleNodeMultiDevice  = "node_multi_device"
	RuleNodeSharedDevice = "node_shared_device"
	RuleNodeScannerLink  = "node_scanner_link"
)

// evalNode 对一个账号的节点侧事实跑规则。三条都是弱信号、不算强证据：设备键是来源地址，
// 手机换网、公司出口共享都会让它们偶发命中，所以只能叠加别的规则一起把账号推进判定。
func evalNode(f NodeRuleFact) []Hit {
	var hits []Hit
	if f.DeviceDays > 0 {
		hits = append(hits, Hit{Code: RuleNodeMultiDevice, Score: weightOf(RuleNodeMultiDevice), Evidence: map[string]any{"days": f.DeviceDays, "max_devices": f.MaxDevices}})
	}
	if f.SharedWith > 0 {
		hits = append(hits, Hit{Code: RuleNodeSharedDevice, Score: weightOf(RuleNodeSharedDevice), Evidence: map[string]any{"other_accounts": f.SharedWith}})
	}
	if f.ScannerEvents > 0 {
		hits = append(hits, Hit{Code: RuleNodeScannerLink, Score: weightOf(RuleNodeScannerLink), Evidence: map[string]any{"events": f.ScannerEvents, "scenarios": f.ScannerScenarios}})
	}
	return hits
}
