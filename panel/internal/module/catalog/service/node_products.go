package service

// 独立节点商品（node_products，2026-11-12 从 node 迁来）：一个商品 = 一个节点，用户在用户端买了加进自己的订阅线路（V-84 二期）。
// 价格只许月 / 季 / 半年 / 年 / 2 年 / 3 年六档，只追加：改价 = 归档旧档、新建一档，订单行指向下单时那一档。
// 购买、持有与履约在 order（资格、下单）与 subscription（授权）；商品下架后不能再买，已购的授权不受影响。
// 审计代号沿用 node.product_*（已落库），资源类型 node_product。

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/catalog/model"
	"github.com/aegispanel/aegis/internal/module/catalog/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	nodeProductNameMax = 120
	nodeProductDescMax = 1000
)

// NodePriceInput 是一档要在售的价格。
type NodePriceInput struct {
	Interval      string
	IntervalCount int
	Amount        decimal.Decimal
}

// NodeProductInput 是新建商品的入参。
type NodeProductInput struct {
	PlanID       uuid.UUID
	NodeID       uuid.UUID
	Name         string
	Description  string
	AllowNew     bool
	AllowRenewal bool
	SortOrder    int
	Prices       []NodePriceInput
	// TrafficBytes 是每月流量（字节）：nil 按 DefaultNodeTraffic（100G），0 = 不限
	TrafficBytes *int64
}

// DefaultNodeTraffic 是独立节点每月流量的默认值：100G（用户 2026-12-02 定「100G的」）。
const DefaultNodeTraffic int64 = 100 << 30

const (
	nodeTrafficMin int64 = 1 << 30   // 1G
	nodeTrafficMax int64 = 100 << 40 // 100T
)

// nodeTrafficValue 把入参换成库里的值：0 = 不限（NULL），其余要在 1G–100T 之间。
func nodeTrafficValue(v int64) (*int64, error) {
	if v == 0 {
		return nil, nil
	}
	if v < nodeTrafficMin || v > nodeTrafficMax {
		return nil, nodeProductInvalid("traffic_bytes", "每月流量是 1G 到 100T，填 0 表示不限")
	}
	return &v, nil
}

// NodeProductPatch 是改商品的入参：只改传了的项；Prices 非 nil 时整体替换在售价格（没变的档不动，变了的归档旧档再新建）。
type NodeProductPatch struct {
	RowVersion   int64
	Name         *string
	Description  *string
	AllowNew     *bool
	AllowRenewal *bool
	SortOrder    *int
	Prices       *[]NodePriceInput
	// TrafficBytes 改每月流量：0 = 不限。只影响之后的新购与续费，已买的授权本期不变
	TrafficBytes *int64
}

func nodeProductInvalid(field, message string) error {
	return errs.Invalid(map[string]string{field: message})
}

func nodePriceKey(interval string, count int) string { return interval + ":" + strconv.Itoa(count) }

var nodePriceTiers = map[string]bool{"month:1": true, "month:3": true, "month:6": true, "year:1": true, "year:2": true, "year:3": true}

func checkNodePriceInputs(in []NodePriceInput) error {
	if len(in) == 0 {
		return nodeProductInvalid("prices", "至少要开一档价格")
	}
	seen := map[string]bool{}
	for _, p := range in {
		k := nodePriceKey(p.Interval, p.IntervalCount)
		if !nodePriceTiers[k] {
			return nodeProductInvalid("prices", "周期只能是月付、季付、半年付、年付")
		}
		if seen[k] {
			return nodeProductInvalid("prices", "同一个周期不能重复")
		}
		seen[k] = true
		if !p.Amount.IsPositive() || p.Amount.Exponent() < -2 || p.Amount.GreaterThan(decimal.NewFromInt(1_000_000)) {
			return nodeProductInvalid("prices", "价格要大于 0，最多两位小数")
		}
	}
	return nil
}

func checkNodeProductText(name, desc string) (string, string, error) {
	name, desc = strings.TrimSpace(name), strings.TrimSpace(desc)
	if n := utf8.RuneCountInString(name); n < 1 || n > nodeProductNameMax {
		return "", "", nodeProductInvalid("name", "名称是 1 到 120 个字")
	}
	if utf8.RuneCountInString(desc) > nodeProductDescMax {
		return "", "", nodeProductInvalid("description", "说明最多 1000 个字")
	}
	return name, desc, nil
}

func nodeProductDBErr(err error) error {
	switch {
	case errors.Is(err, repo.ErrNodeProductExists):
		return errs.Newf(errs.Conflict, "这个节点已经有在售的商品，先下架它再新建")
	case errors.Is(err, repo.ErrNodePriceExists):
		return errs.Newf(errs.Conflict, "同一个周期已有在售价格")
	case errors.Is(err, repo.ErrNodeProductCheck):
		return errs.Newf(errs.ValidationFailed, "商品数据不合法")
	}
	return err
}

func nodePriceAudit(in []NodePriceInput) []string {
	out := make([]string, len(in))
	for i, p := range in {
		out[i] = nodePriceKey(p.Interval, p.IntervalCount) + "=" + p.Amount.StringFixed(2)
	}
	return out
}

// CreateNodeProduct 把一个节点上架成商品：可以挂一个订阅套餐（买家要正好有这个套餐），不挂则买家有任意生效的订阅套餐即可（用户 2026-11-21 定）；
// 节点不存在、已退役或没开独立售卖回校验错误；这个节点已有在售商品回 Conflict。
func (s *Service) CreateNodeProduct(ctx context.Context, in NodeProductInput) (NodeProduct, error) {
	port, err := s.saleNodesPort()
	if err != nil {
		return NodeProduct{}, err
	}
	if in.PlanID != uuid.Nil {
		plans, err := s.PlansByIDs(ctx, []uuid.UUID{in.PlanID})
		if err != nil {
			return NodeProduct{}, err
		}
		plan, ok := plans[in.PlanID]
		if !ok {
			return NodeProduct{}, nodeProductInvalid("plan_id", "套餐不存在")
		}
		// 一次性套餐也能挂（用户 2026-12-02 定「任何在用套餐都能买」）
		if plan.DeletedAt != nil {
			return NodeProduct{}, nodeProductInvalid("plan_id", "套餐已删除，换一个套餐")
		}
	}
	name, desc, err := checkNodeProductText(in.Name, in.Description)
	if err != nil {
		return NodeProduct{}, err
	}
	traffic := DefaultNodeTraffic
	if in.TrafficBytes != nil {
		traffic = *in.TrafficBytes
	}
	trafficVal, err := nodeTrafficValue(traffic)
	if err != nil {
		return NodeProduct{}, err
	}
	if err := checkNodePriceInputs(in.Prices); err != nil {
		return NodeProduct{}, err
	}
	var out NodeProduct
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		// 锁节点行：与改售卖开关、退役互斥
		node, ok, err := port.LockSaleNode(ctx, in.NodeID)
		if err != nil {
			return err
		}
		if !ok || node.Gone {
			return nodeProductInvalid("node_id", "节点不存在或已退役")
		}
		if !node.AllowSale {
			return nodeProductInvalid("node_id", "请先在节点列表打开独立售卖")
		}
		var planID *uuid.UUID
		if in.PlanID != uuid.Nil {
			planID = &in.PlanID
		}
		p := &model.NodeProduct{
			PlanID: planID,
			NodeID: in.NodeID, Name: name, Description: desc, Status: NodeProductActive,
			AllowNewPurchase: in.AllowNew, AllowRenewal: in.AllowRenewal, SortOrder: in.SortOrder,
			TrafficBytes: trafficVal,
		}
		if err := s.repo.InsertNodeProduct(ctx, p); err != nil {
			return nodeProductDBErr(err)
		}
		for _, pr := range in.Prices {
			row := &model.NodeProductPrice{ProductID: p.ID, BillingInterval: pr.Interval, IntervalCount: pr.IntervalCount, UnitAmount: pr.Amount, Status: NodeProductActive}
			if err := s.repo.InsertNodePrice(ctx, row); err != nil {
				return nodeProductDBErr(err)
			}
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: "node.product_create", ResourceType: "node_product", ResourceID: &p.ID,
			Data: map[string]any{"plan_id": in.PlanID.String(), "node_id": in.NodeID.String(), "name": name, "prices": nodePriceAudit(in.Prices)},
		}); err != nil {
			return err
		}
		out, err = s.NodeProduct(ctx, p.ID)
		return err
	})
	return out, err
}

// UpdateNodeProduct 改商品：名称、说明、新购与续费开关、排序、价格。row_version 不符回 Conflict。已下架的商品不能改。
func (s *Service) UpdateNodeProduct(ctx context.Context, id uuid.UUID, in NodeProductPatch) (NodeProduct, error) {
	fields := map[string]any{}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if n := utf8.RuneCountInString(name); n < 1 || n > nodeProductNameMax {
			return NodeProduct{}, nodeProductInvalid("name", "名称是 1 到 120 个字")
		}
		fields["name"] = name
	}
	if in.Description != nil {
		desc := strings.TrimSpace(*in.Description)
		if utf8.RuneCountInString(desc) > nodeProductDescMax {
			return NodeProduct{}, nodeProductInvalid("description", "说明最多 1000 个字")
		}
		fields["description"] = desc
	}
	if in.AllowNew != nil {
		fields["allow_new_purchase"] = *in.AllowNew
	}
	if in.AllowRenewal != nil {
		fields["allow_renewal"] = *in.AllowRenewal
	}
	if in.SortOrder != nil {
		fields["sort_order"] = *in.SortOrder
	}
	if in.TrafficBytes != nil {
		v, err := nodeTrafficValue(*in.TrafficBytes)
		if err != nil {
			return NodeProduct{}, err
		}
		fields["traffic_bytes"] = v
	}
	if in.Prices != nil {
		if err := checkNodePriceInputs(*in.Prices); err != nil {
			return NodeProduct{}, err
		}
	}
	if len(fields) == 0 && in.Prices == nil {
		return NodeProduct{}, nodeProductInvalid("name", "没有要改的内容")
	}
	var out NodeProduct
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		cur, ok, err := s.repo.NodeProductByID(ctx, id, repo.ForUpdate)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		if cur.Status != NodeProductActive {
			return errs.Newf(errs.Conflict, "这个商品已下架，不能再改")
		}
		if cur.RowVersion != in.RowVersion {
			return errs.Newf(errs.Conflict, "商品刚被别人改过，请刷新后再改")
		}
		changed := make([]string, 0, len(fields)+1)
		for k := range fields {
			changed = append(changed, k)
		}
		if in.Prices != nil {
			if err := s.replaceNodePrices(ctx, id, *in.Prices); err != nil {
				return err
			}
			changed = append(changed, "prices")
		}
		if ok, err := s.repo.UpdateNodeProduct(ctx, id, in.RowVersion, fields); err != nil {
			return nodeProductDBErr(err)
		} else if !ok {
			return errs.Newf(errs.Conflict, "商品刚被别人改过，请刷新后再改")
		}
		data := map[string]any{"changed": changed}
		if in.Prices != nil {
			data["prices"] = nodePriceAudit(*in.Prices)
		}
		if err := s.audit.Write(ctx, auditsvc.Event{Action: "node.product_update", ResourceType: "node_product", ResourceID: &id, Data: data}); err != nil {
			return err
		}
		out, err = s.NodeProduct(ctx, id)
		return err
	})
	return out, err
}

// replaceNodePrices 把商品的在售价格换成 want：没变的档不动，不在 want 里的或金额变了的归档，新增与变了的新建。
func (s *Service) replaceNodePrices(ctx context.Context, productID uuid.UUID, want []NodePriceInput) error {
	prices, err := s.repo.NodePricesByProducts(ctx, []uuid.UUID{productID})
	if err != nil {
		return err
	}
	wantBy := map[string]NodePriceInput{}
	for _, w := range want {
		wantBy[nodePriceKey(w.Interval, w.IntervalCount)] = w
	}
	have := map[string]bool{}
	now := s.now()
	for _, p := range prices[productID] {
		if p.Status != NodeProductActive {
			continue
		}
		k := nodePriceKey(p.BillingInterval, p.IntervalCount)
		if w, ok := wantBy[k]; ok && w.Amount.Equal(p.UnitAmount) {
			have[k] = true
			continue
		}
		if err := s.repo.ArchiveNodePrice(ctx, p.ID, now); err != nil {
			return err
		}
	}
	for k, w := range wantBy {
		if have[k] {
			continue
		}
		row := &model.NodeProductPrice{ProductID: productID, BillingInterval: w.Interval, IntervalCount: w.IntervalCount, UnitAmount: w.Amount, Status: NodeProductActive}
		if err := s.repo.InsertNodePrice(ctx, row); err != nil {
			return nodeProductDBErr(err)
		}
	}
	return nil
}

// ArchiveNodeProduct 下架商品：不能再新购或续费，已购的授权照常到期。row_version 不符回 Conflict；已下架回 Conflict。
func (s *Service) ArchiveNodeProduct(ctx context.Context, id uuid.UUID, rowVersion int64) (NodeProduct, error) {
	var out NodeProduct
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		cur, ok, err := s.repo.NodeProductByID(ctx, id, repo.ForUpdate)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		if cur.Status != NodeProductActive {
			return errs.Newf(errs.Conflict, "这个商品已经下架")
		}
		if cur.RowVersion != rowVersion {
			return errs.Newf(errs.Conflict, "商品刚被别人改过，请刷新后再改")
		}
		if ok, err := s.repo.UpdateNodeProduct(ctx, id, rowVersion, map[string]any{"status": NodeProductArchived}); err != nil {
			return err
		} else if !ok {
			return errs.Newf(errs.Conflict, "商品刚被别人改过，请刷新后再改")
		}
		if err := s.audit.Write(ctx, auditsvc.Event{Action: "node.product_archive", ResourceType: "node_product", ResourceID: &id, Data: map[string]any{"name": cur.Name}}); err != nil {
			return err
		}
		out, err = s.NodeProduct(ctx, id)
		return err
	})
	return out, err
}
