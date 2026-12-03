package service

// 独立节点商品的读：后台与用户端列表共用的商品视图，以及给 order（下单取价、付款时查下架）与 subscription（改绑看套餐）的口。
// 节点事实（名字、退役、售卖开关）属 node，经 SaleNodes 端口批量取，不连 nodes 表。

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/catalog/model"
	"github.com/aegispanel/aegis/internal/module/catalog/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// SaleNode 是一个节点在售卖上的事实（node 提供）。
type SaleNode struct {
	// Name 是展示名（展示名优先，没有用名称）
	Name string
	// Gone 为真表示节点已退役或已删除
	Gone bool
	// AllowSale 是节点的独立售卖开关（allow_standalone_sale）
	AllowSale bool
}

// SaleNodes 是商品要的节点事实，由 node service 实现。
type SaleNodes interface {
	// SaleNodeFacts 批量取节点事实（一条 SQL，含已删除的节点）；不存在的 id 不在返回的 map 里。
	SaleNodeFacts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]SaleNode, error)
	// LockSaleNode 锁住一个没删除的节点行并取事实（上架时用）；不存在或已删除回 false。
	LockSaleNode(ctx context.Context, id uuid.UUID) (SaleNode, bool, error)
}

// UseSaleNodes 只在启动装配时调用（不并发安全）。
func (s *Service) UseSaleNodes(n SaleNodes) { s.saleNodes = n }

// 商品与价格状态（库里 CHECK 同口径）。
const (
	NodeProductActive   = "active"
	NodeProductArchived = "archived"
)

// NodeProductPrice 是商品的一档价格。
type NodeProductPrice struct {
	ID            uuid.UUID
	Interval      string
	IntervalCount int
	Amount        decimal.Decimal
	Status        string
}

// NodeProduct 是一个独立节点商品（后台与用户端列表共用）。
type NodeProduct struct {
	ID       uuid.UUID
	PlanID   *uuid.UUID
	NodeID   uuid.UUID
	NodeName string
	// NodeLive 为假表示节点已退役、已删除，或挂了套餐的商品所在节点关了独立售卖：商品不该再卖
	NodeLive     bool
	Name         string
	Description  string
	Status       string
	AllowNew     bool
	AllowRenewal bool
	SortOrder    int
	RowVersion   int64
	CreatedAt    time.Time
	// TrafficBytes 是每月流量（字节）；空 = 不限
	TrafficBytes *int64
	// Prices 是全部价格档：在售的在前（NodeProductOffer 返回的不带）
	Prices []NodeProductPrice
}

// NodeOffer 是按价格档解出来的一档：商品（不带 Prices）与这一档。
type NodeOffer struct {
	NodeProduct
	Price NodeProductPrice
}

func nodePriceView(pr model.NodeProductPrice) NodeProductPrice {
	return NodeProductPrice{ID: pr.ID, Interval: pr.BillingInterval, IntervalCount: pr.IntervalCount, Amount: pr.UnitAmount, Status: pr.Status}
}

// nodeLive 与原来连 nodes 表时的口径一致：节点没退役没删除，挂了套餐的商品还要节点开着独立售卖；旧商品不看开关。
func nodeLive(n SaleNode, ok bool, planID *uuid.UUID) bool {
	return ok && !n.Gone && (planID == nil || n.AllowSale)
}

func nodeProductView(p model.NodeProduct, n SaleNode, ok bool, prices []model.NodeProductPrice) NodeProduct {
	out := NodeProduct{
		ID: p.ID, PlanID: p.PlanID, NodeID: p.NodeID, NodeName: n.Name, NodeLive: nodeLive(n, ok, p.PlanID),
		Name: p.Name, Description: p.Description, Status: p.Status, AllowNew: p.AllowNewPurchase, AllowRenewal: p.AllowRenewal,
		SortOrder: p.SortOrder, RowVersion: p.RowVersion, CreatedAt: p.CreatedAt, TrafficBytes: p.TrafficBytes,
	}
	if prices != nil {
		out.Prices = make([]NodeProductPrice, len(prices))
		for i, pr := range prices {
			out.Prices[i] = nodePriceView(pr)
		}
	}
	return out
}

func (s *Service) saleNodesPort() (SaleNodes, error) {
	if s.saleNodes == nil {
		return nil, errs.New(errs.Unavailable)
	}
	return s.saleNodes, nil
}

// nodeFacts 批量取这些商品所在节点的事实（一次往返）。
func (s *Service) nodeFacts(ctx context.Context, rows []model.NodeProduct) (map[uuid.UUID]SaleNode, error) {
	port, err := s.saleNodesPort()
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	seen := make(map[uuid.UUID]bool, len(rows))
	for _, r := range rows {
		if !seen[r.NodeID] {
			seen[r.NodeID] = true
			ids = append(ids, r.NodeID)
		}
	}
	return port.SaleNodeFacts(ctx, ids)
}

// nodeProductViews 拼商品视图：价格档一条 SQL、节点事实一次往返。
func (s *Service) nodeProductViews(ctx context.Context, rows []model.NodeProduct) ([]NodeProduct, error) {
	facts, err := s.nodeFacts(ctx, rows)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	prices, err := s.repo.NodePricesByProducts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]NodeProduct, len(rows))
	for i, r := range rows {
		n, ok := facts[r.NodeID]
		ps := prices[r.ID]
		if ps == nil {
			ps = []model.NodeProductPrice{}
		}
		out[i] = nodeProductView(r, n, ok, ps)
	}
	return out, nil
}

// ListNodeProducts 列出全部商品（含已下架的）与各自的价格档。
func (s *Service) ListNodeProducts(ctx context.Context) ([]NodeProduct, error) {
	rows, err := s.repo.ListNodeProducts(ctx)
	if err != nil {
		return nil, err
	}
	return s.nodeProductViews(ctx, rows)
}

// NodeProduct 取一个商品与它的全部价格档；不存在回 NotFound。
func (s *Service) NodeProduct(ctx context.Context, id uuid.UUID) (NodeProduct, error) {
	r, ok, err := s.repo.NodeProductByID(ctx, id, repo.NoLock)
	if err != nil {
		return NodeProduct{}, err
	}
	if !ok {
		return NodeProduct{}, errs.New(errs.NotFound)
	}
	views, err := s.nodeProductViews(ctx, []model.NodeProduct{r})
	if err != nil {
		return NodeProduct{}, err
	}
	return views[0], nil
}

// NodeProductOffer 按价格档取商品与这一档，并核对能卖：价格档不存在回 NotFound；商品下架、这一档归档或节点不能卖了回
// 带 fields.reason = price_gone 的 409（用户端据此重新报价）。lock 为真时锁商品行（建单事务里用）。
// 买家能不能买（套餐资格、持有情况、新购 / 续费开关）由 order 判。
func (s *Service) NodeProductOffer(ctx context.Context, priceID uuid.UUID, lock bool) (NodeOffer, error) {
	l := repo.NoLock
	if lock {
		l = repo.ForUpdate
	}
	p, price, ok, err := s.repo.NodeProductByPrice(ctx, priceID, l)
	if err != nil {
		return NodeOffer{}, err
	}
	if !ok {
		return NodeOffer{}, errs.New(errs.NotFound)
	}
	facts, err := s.nodeFacts(ctx, []model.NodeProduct{p})
	if err != nil {
		return NodeOffer{}, err
	}
	n, found := facts[p.NodeID]
	out := NodeOffer{NodeProduct: nodeProductView(p, n, found, nil), Price: nodePriceView(price)}
	if p.Status != NodeProductActive || price.Status != NodeProductActive || !out.NodeLive {
		return NodeOffer{}, priceGoneError("这个节点已下架或价格已调整，请重新选择")
	}
	return out, nil
}

// NodeProductArchived 报告商品此刻是否已下架（付款时判断：下架前下的待付单到账后不开通，钱转余额）。
// 商品不存在、节点不能卖了都当作已下架。
// 共享锁持到结算事务结束：删节点在同一事务里下架商品（UPDATE）会等它，结算要么先完成（删节点核对授权时发现变了回 409），
// 要么等删节点提交后读到已下架、钱转余额；不加锁时结算读完「在售」后仍可能在删除提交后给已删的节点开出授权。
func (s *Service) NodeProductArchived(ctx context.Context, productID uuid.UUID) (bool, error) {
	p, ok, err := s.repo.NodeProductByID(ctx, productID, repo.ForShare)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	facts, err := s.nodeFacts(ctx, []model.NodeProduct{p})
	if err != nil {
		return false, err
	}
	n, found := facts[p.NodeID]
	return p.Status != NodeProductActive || !nodeLive(n, found, p.PlanID), nil
}

// NodeBindPlans 是这个节点挂过的商品所属的套餐（含已下架的商品）；open 为真表示不限套餐（没有商品，或有没挂套餐的旧商品）。
// subscription 判独立节点能放进哪些订阅时用。
func (s *Service) NodeBindPlans(ctx context.Context, nodeID uuid.UUID) ([]uuid.UUID, bool, error) {
	return s.repo.NodeProductPlans(ctx, nodeID)
}
