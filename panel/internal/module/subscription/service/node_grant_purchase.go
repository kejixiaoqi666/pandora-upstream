package service

// 独立节点购买落授权（V-84 二期）：商品、价格、能不能买由 node 判断，付款后的履约与持有情况的读在这里（node_grants 属本模块）。
// 没有有效授权就新建（来源 order），已有就在原到期日上顺延一个周期；审计动作沿用 node.grant_purchase / node.grant_renew。

import (
	"context"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
)

// HeldNodeGrant 是买家此刻持有的一条有效授权（未收回、未过期）。
type HeldNodeGrant struct {
	// ExpiresAt 为空表示长期有效（后台赠的），不能再买
	ExpiresAt *time.Time
	Source    string
	// SubscriptionID 是节点放在哪一份（为空 = 还没放进任何一份）
	SubscriptionID *uuid.UUID
}

// HeldNodeGrants 是买家此刻持有的有效授权：节点 id → 持有情况（门户商品列表用）。
func (s *Service) HeldNodeGrants(ctx context.Context, userID uuid.UUID) (map[uuid.UUID]HeldNodeGrant, error) {
	rows, err := s.repo.NodeGrantsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := map[uuid.UUID]HeldNodeGrant{}
	for _, g := range rows {
		if g.Status == NodeGrantActive && (g.ExpiresAt == nil || g.ExpiresAt.After(now)) {
			out[g.NodeID] = HeldNodeGrant{ExpiresAt: g.ExpiresAt, Source: g.Source, SubscriptionID: g.SubscriptionID}
		}
	}
	return out, nil
}

// NodeGrantHolding 是买家在这个节点上的有效授权（加行锁，下单取价用）：到期了、周期任务还没翻状态的当没有。
func (s *Service) NodeGrantHolding(ctx context.Context, nodeID, userID uuid.UUID) (HeldNodeGrant, bool, error) {
	g, held, err := s.repo.ActiveNodeGrantFor(ctx, nodeID, userID)
	if err != nil || !held {
		return HeldNodeGrant{}, false, err
	}
	if g.ExpiresAt != nil && !g.ExpiresAt.After(s.now()) {
		return HeldNodeGrant{}, false, nil // 购买时会顺延成从现在起算
	}
	return HeldNodeGrant{ExpiresAt: g.ExpiresAt, Source: g.Source, SubscriptionID: g.SubscriptionID}, true, nil
}

// NodePurchase 是独立节点购买的履约入参：付款成功的订单把节点授权给买家。
type NodePurchase struct {
	UserID        uuid.UUID
	NodeID        uuid.UUID
	OrderID       uuid.UUID
	OrderNo       string
	Interval      string
	IntervalCount int
	PaidAt        time.Time
	// SubscriptionID 是下单时选的那份订阅：新建授权绑它；续费时原授权还没绑才绑它，已绑的不动
	SubscriptionID *uuid.UUID
	// TrafficBytes 是商品此刻的每月流量（00183）；为空 = 不限。新建授权按它设限额、以付款时间为锚点；
	// 续费把限额同步成它（原来不限的从付款时间起锚定），已用与锚点不动
	TrafficBytes *int64
}

// ApplyNodePurchase 履约：买家在这个节点上没有有效授权就新建一条（来源 order，到期 = 付款时间 + 一个周期）；
// 已有且未过期就在原到期日上顺延一个周期；已过期但周期任务还没翻状态的当没有。
// 长期有效的授权不动（下单时就拒了，这里只是兜底）。加入调用方（order 履约）的事务。
func (s *Service) ApplyNodePurchase(ctx context.Context, in NodePurchase) error {
	gn, err := s.grantNodesPort()
	if err != nil {
		return err
	}
	price := PriceSnapshot{Interval: in.Interval, IntervalCount: in.IntervalCount}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		cur, held, err := s.repo.ActiveNodeGrantFor(ctx, in.NodeID, in.UserID)
		if err != nil {
			return err
		}
		now := s.now()
		var g model.NodeGrant
		switch {
		case held && cur.ExpiresAt == nil:
			return nil
		case held && cur.ExpiresAt.After(now):
			end := PeriodEndFor(*cur.ExpiresAt, price)
			fields := map[string]any{"expires_at": end, "order_id": in.OrderID}
			renewTrafficFields(fields, cur, in)
			if cur.SubscriptionID == nil && in.SubscriptionID != nil {
				fields["subscription_id"] = *in.SubscriptionID
				cur.SubscriptionID = in.SubscriptionID
			}
			if err := s.repo.UpdateNodeGrantFields(ctx, cur.ID, fields); err != nil {
				return nodeGrantDBErr(err)
			}
			g = cur
			g.ExpiresAt = &end
			if err := s.audit.Write(ctx, auditsvc.Event{
				Action: "node.grant_renew", ResourceType: "user", ResourceID: &in.UserID, Data: purchaseAuditData(g, in.NodeID, in.OrderNo),
			}); err != nil {
				return err
			}
		default:
			if held {
				// 过期未翻状态的旧授权先收口，再开新的（唯一索引只允许一条有效）
				if _, err := s.repo.ExpireNodeGrantByID(ctx, cur.ID, now); err != nil {
					return err
				}
			}
			end := PeriodEndFor(in.PaidAt, price)
			orderID := in.OrderID
			subID := in.SubscriptionID
			if subID == nil && held {
				subID = cur.SubscriptionID // 过期未翻状态的旧授权绑的那份，接着用
			}
			g = model.NodeGrant{
				NodeID: in.NodeID, UserID: in.UserID, SubscriptionID: subID, Source: NodeGrantSourceOrder, Status: NodeGrantActive,
				ExpiresAt: &end, Note: "节点购买 " + in.OrderNo, OrderID: &orderID,
			}
			if in.TrafficBytes != nil {
				anchor := in.PaidAt.Truncate(time.Microsecond)
				periodEnd := nextGrantTrafficEnd(anchor, anchor)
				g.TrafficLimit, g.TrafficAnchor, g.TrafficPeriodEnd = in.TrafficBytes, &anchor, &periodEnd
			}
			if err := s.repo.InsertNodeGrant(ctx, &g); err != nil {
				return nodeGrantDBErr(err)
			}
			if err := s.audit.Write(ctx, auditsvc.Event{
				Action: "node.grant_purchase", ResourceType: "user", ResourceID: &in.UserID, Data: purchaseAuditData(g, in.NodeID, in.OrderNo),
			}); err != nil {
				return err
			}
		}
		gn.MarkUsersChanged(ctx)
		return nil
	})
}

// renewTrafficFields 续费时把授权的流量限额同步成商品此刻的值：商品不限 → 授权不限（三列清空、已用归零）；
// 原来不限、现在限 → 从付款时间起锚定新开一期；原来就限 → 只改限额，已用与锚点不动（续费不清已用）。
func renewTrafficFields(fields map[string]any, cur model.NodeGrant, in NodePurchase) {
	switch {
	case in.TrafficBytes == nil:
		fields["traffic_limit"], fields["traffic_anchor"], fields["traffic_period_end"], fields["traffic_used"] = nil, nil, nil, 0
	case cur.TrafficLimit == nil:
		anchor := in.PaidAt.Truncate(time.Microsecond)
		fields["traffic_limit"], fields["traffic_anchor"], fields["traffic_period_end"], fields["traffic_used"] =
			*in.TrafficBytes, anchor, nextGrantTrafficEnd(anchor, anchor), 0
	default:
		fields["traffic_limit"] = *in.TrafficBytes
	}
}

func purchaseAuditData(g model.NodeGrant, nodeID uuid.UUID, orderNo string) map[string]any {
	return map[string]any{"grant_id": g.ID.String(), "node_id": nodeID.String(), "order_no": orderNo, "expires_at": g.ExpiresAt.UTC().Format(time.RFC3339)}
}
