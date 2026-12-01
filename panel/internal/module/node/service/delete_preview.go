package service

// 删节点、删服务器前的预检（C2，规划第 5 节「简化方案」）：只读，列出这次删除真有的风险，弹窗只显示有的那几条。
// 删节点时「单独卖的这个节点」（节点商品下架、授权作废与退款）经 NodeSales 端口交给 order（钱与订单属它），
// 删除请求带回预检看到的退款合计，order 在删除事务里重算，对不上回 409 带新数（order/service/node_sales.go）。

import (
	"context"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// NodeSales 由 app 适配到 order 的 PreviewNodeSales / WindDownNodeSales。
type NodeSales interface {
	PreviewNodeSales(ctx context.Context, nodeID uuid.UUID) (NodeSalesImpact, error)
	// WindDownNodeSales 加入调用方事务：重算退款、与 expectedRefund 不一致回 409，一致就下架商品、退款、收回授权
	WindDownNodeSales(ctx context.Context, nodeID uuid.UUID, nodeName string, expectedRefund decimal.Decimal) (NodeSalesImpact, error)
}

// NodeSalesImpact 是删节点对单独卖的这个节点的影响。
type NodeSalesImpact struct {
	// ActiveProducts 是会下架的在售节点商品名
	ActiveProducts []string
	// RefundUsers、RefundTotal 是会按剩余天数退到余额的人数与合计（用订单买的、没到期的授权）
	RefundUsers int
	RefundTotal decimal.Decimal
	// VoidOnlyUsers 是只作废、不退款的人数（后台送的授权，或付费段已用完、按分截断后退 0 元的）
	VoidOnlyUsers int
	// PaidGrants 是有效的付费授权数：付费段还没用完，不看退款是否为正（实付很小时按分截断会退 0 元）
	PaidGrants int
}

// sold 报告这个节点还算不算在单独卖：有在售的节点商品，或有有效的付费授权（第 86 项）。删服务器的预检与删除都只用它判。
func (n NodeSalesImpact) sold() bool {
	return len(n.ActiveProducts) > 0 || n.PaidGrants > 0
}

// UseNodeSales 只在启动装配时调用（不并发安全）。
func (s *Service) UseNodeSales(n NodeSales) { s.sales = n }

// EmptiedPoolRisk 是删掉节点后会没有在役节点的权限组，以及绑着它的在用套餐。
type EmptiedPoolRisk struct {
	ID    uuid.UUID
	Name  string
	Plans []string
}

// BrokenChainRisk 是会断的链式组：Role 是 entry（节点是入口，整组断）或 landing（节点是某个成员的落地）。
type BrokenChainRisk struct {
	GroupID uuid.UUID
	Name    string
	Role    string
}

// NodeDeletePreview 是删一个节点前的预检。
type NodeDeletePreview struct {
	ID            uuid.UUID
	Name          string
	ServingStatus string
	RowVersion    int64
	OnlineUsers   int
	// EmptiedPools 只列绑着在用套餐的组（没套餐的组空了不影响谁）
	EmptiedPools []EmptiedPoolRisk
	BrokenChains []BrokenChainRisk
	NodeSalesImpact
}

// PreviewNodeDelete 是删节点前的预检；节点不存在或已删除回 NotFound。
func (s *Service) PreviewNodeDelete(ctx context.Context, id uuid.UUID) (NodeDeletePreview, error) {
	n, ok, err := s.repo.NodeByID(ctx, id, false)
	if err != nil {
		return NodeDeletePreview{}, err
	}
	if !ok {
		return NodeDeletePreview{}, errs.New(errs.NotFound)
	}
	out := NodeDeletePreview{ID: n.ID, Name: displayOrName(n), ServingStatus: n.ServingStatus, RowVersion: n.RowVersion,
		EmptiedPools: []EmptiedPoolRisk{}, NodeSalesImpact: NodeSalesImpact{ActiveProducts: []string{}, RefundTotal: decimal.Zero}}
	live, err := s.NodeLiveStats(ctx, []uuid.UUID{id})
	if err != nil {
		return NodeDeletePreview{}, err
	}
	out.OnlineUsers = live[id].OnlineUsers
	pools, err := s.repo.PoolsEmptiedBy(ctx, id)
	if err != nil {
		return NodeDeletePreview{}, err
	}
	if len(pools) > 0 && s.catalog != nil && s.inUse != nil {
		ids := make([]uuid.UUID, 0, len(pools))
		for _, p := range pools {
			ids = append(ids, p.ID)
		}
		plans, err := s.poolLivePlans(ctx, ids)
		if err != nil {
			return NodeDeletePreview{}, err
		}
		for _, p := range pools {
			if len(plans[p.ID]) > 0 {
				out.EmptiedPools = append(out.EmptiedPools, EmptiedPoolRisk{ID: p.ID, Name: p.Name, Plans: plans[p.ID]})
			}
		}
	}
	chains, err := s.repo.ChainsBrokenBy(ctx, id)
	if err != nil {
		return NodeDeletePreview{}, err
	}
	out.BrokenChains = make([]BrokenChainRisk, 0, len(chains))
	for _, c := range chains {
		out.BrokenChains = append(out.BrokenChains, BrokenChainRisk(c))
	}
	if s.sales != nil {
		if out.NodeSalesImpact, err = s.sales.PreviewNodeSales(ctx, id); err != nil {
			return NodeDeletePreview{}, err
		}
	}
	return out, nil
}

// ServerDeleteNode 是删服务器时受影响的一个节点：Action 是 retire（在役的，会下线）或 unbind（草稿、已停用的，只解绑留作配置）。
type ServerDeleteNode struct {
	ID       uuid.UUID
	Name     string
	Protocol string
	Action   string
	// Sold 为真表示这个节点还有在售的节点商品或要退款的付费授权：服务器删不了，要先到节点页逐个删（会下架、退款）
	Sold bool
}

// 删服务器时节点的去向（ServerDeleteNode.Action）。
const (
	ServerDeleteRetire = "retire"
	ServerDeleteUnbind = "unbind"
)

// ServerDeletePreview 是删一台服务器前的预检：会下线和会解绑的节点、这些节点合计的在线人数（按节点相加）。
type ServerDeletePreview struct {
	ID          uuid.UUID
	Name        string
	Status      string
	RowVersion  int64
	Nodes       []ServerDeleteNode
	OnlineUsers int
}

// PreviewServerDelete 是删服务器前的预检；服务器不存在或已删除回 NotFound。
func (s *Service) PreviewServerDelete(ctx context.Context, id uuid.UUID) (ServerDeletePreview, error) {
	m, ok, err := s.repo.ServerByID(ctx, id, false)
	if err != nil {
		return ServerDeletePreview{}, err
	}
	if !ok {
		return ServerDeletePreview{}, errs.New(errs.NotFound)
	}
	rows, err := s.repo.ServerLiveNodes(ctx, id)
	if err != nil {
		return ServerDeletePreview{}, err
	}
	out := ServerDeletePreview{ID: m.ID, Name: m.Name, Status: m.Status, RowVersion: m.RowVersion, Nodes: make([]ServerDeleteNode, 0, len(rows))}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		action := ServerDeleteUnbind
		if r.ServingStatus == NodeActive {
			action = ServerDeleteRetire
		}
		protocol := ""
		if r.NodeType != nil {
			protocol = *r.NodeType
		}
		out.Nodes = append(out.Nodes, ServerDeleteNode{ID: r.ID, Name: r.Name, Protocol: protocol, Action: action})
		ids = append(ids, r.ID)
	}
	sold, err := s.soldNodes(ctx, rows)
	if err != nil {
		return ServerDeletePreview{}, err
	}
	for i := range out.Nodes {
		out.Nodes[i].Sold = sold[out.Nodes[i].ID]
	}
	live, err := s.NodeLiveStats(ctx, ids)
	if err != nil {
		return ServerDeletePreview{}, err
	}
	for _, st := range live {
		out.OnlineUsers += st.OnlineUsers
	}
	return out, nil
}

// soldNodes 挑出还在单独卖的节点：有在售的节点商品，或有有效的付费授权（NodeSalesImpact.sold；
// 不用「退款人数 > 0」，按分截断后退 0 元的付费授权照样挡，PR #79 补审应改 2）。
// 删服务器不替它们下架、退款（多个节点的退款不在一个事务里批量做），只挡住、让管理员到节点页逐个删。
func (s *Service) soldNodes(ctx context.Context, rows []repo.ServerNodeRow) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	if s.sales == nil {
		return out, nil
	}
	for _, r := range rows {
		impact, err := s.sales.PreviewNodeSales(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		if impact.sold() {
			out[r.ID] = true
		}
	}
	return out, nil
}
