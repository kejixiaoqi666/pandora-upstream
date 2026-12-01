package service

// 独立节点购买落授权（V-84 二期）：商品、价格、能不能买由 node 判断，付款后的履约与持有情况的读在这里（node_grants 属本模块）。
// 没有有效授权就新建（来源 order），已有就在原到期日上顺延一个周期；审计动作沿用 node.grant_purchase / node.grant_renew。
// 续费时原来绑的那份已过期、冻住的流量也用完了（第 80 项的口径），付了钱也用不上：履约时改绑到这个用户生效中的那份
// （待拍板第 90 项，Puck 12-01 定 A），审计 node.grant_rebind_renewal；一份生效中的都没有时，报价先提示（NodeRenewalUsable）。

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
)

// HeldNodeGrant 是买家此刻持有的一条有效授权（未收回、未过期）。
type HeldNodeGrant struct {
	// ExpiresAt 为空表示长期有效（后台赠的），不能再买
	ExpiresAt *time.Time
	Source    string
	// SubscriptionID 是节点放在哪一份（为空 = 还没放进任何一份）
	SubscriptionID *uuid.UUID
}

// HeldNodeGrants 是买家此刻持有的有效授权：节点 id → 持有情况（用户端商品列表用）。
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

// NodeGrantHolding 是买家在这个节点上的有效授权（不加锁，取价与报价用）：到期了、周期任务还没翻状态的当没有。
// 建单事务里定好放进哪一份后，再经 LockNodePurchase 按锁序锁住并复核。
func (s *Service) NodeGrantHolding(ctx context.Context, nodeID, userID uuid.UUID) (HeldNodeGrant, bool, error) {
	return s.nodeGrantHolding(ctx, nodeID, userID, false)
}

// LockNodePurchase 建节点购买单时按锁序加锁：先锁要放进的那份订阅（lockGrantTarget），再锁买家在这个节点上的有效授权，
// 返回锁后的持有情况（口径同 NodeGrantHolding），由 order 与取价时的比对。零应付单在建单事务里当场履约（ApplyNodePurchase），
// 锁到提交，履约看到的就是取价时那个状态。原来取价时就对授权加 FOR UPDATE、履约时才锁订阅，与终止、改绑反序会死锁（P3.5 补审）。
// 这里有意不看 lockGrantTarget 返回的订阅状态（含找不到）：只为按锁序先锁住它。新买时目标订阅如果刚被终止或已不属于买家，
// 由履约时的 purchaseBindTarget 在同一把锁下再判（不绑），建单这里不因此拒单。
func (s *Service) LockNodePurchase(ctx context.Context, userID, nodeID, subscriptionID uuid.UUID) (HeldNodeGrant, bool, error) {
	if _, _, err := s.lockGrantTarget(ctx, userID, subscriptionID); err != nil {
		return HeldNodeGrant{}, false, err
	}
	return s.nodeGrantHolding(ctx, nodeID, userID, true)
}

func (s *Service) nodeGrantHolding(ctx context.Context, nodeID, userID uuid.UUID, lock bool) (HeldNodeGrant, bool, error) {
	g, held, err := s.repo.ActiveNodeGrantFor(ctx, nodeID, userID, lock)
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
}

// ApplyNodePurchase 履约：买家在这个节点上没有有效授权就新建一条（来源 order，到期 = 付款时间 + 一个周期）；
// 已有且未过期就在原到期日上顺延一个周期；已过期但周期任务还没翻状态的当没有。
// 长期有效的授权不动（下单时就拒了，这里只是兜底）。加入调用方（order 履约）的事务。
// 要绑的那份在付款前已停用（终止、分销销毁、续费窗口已关）就不绑：授权照建，节点暂停等改绑（purchaseBindTarget）。
func (s *Service) ApplyNodePurchase(ctx context.Context, in NodePurchase) error {
	gn, err := s.grantNodesPort()
	if err != nil {
		return err
	}
	price := PriceSnapshot{Interval: in.Interval, IntervalCount: in.IntervalCount}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		bindTo, err := s.purchaseBindTarget(ctx, in)
		if err != nil {
			return err
		}
		// 先锁订阅、后锁授权：要改绑去的那份也在锁授权之前锁住
		stale, err := s.staleRenewalTarget(ctx, in, bindTo)
		if err != nil {
			return err
		}
		if stale != nil {
			bindTo = stale.to
		}
		cur, held, err := s.repo.ActiveNodeGrantFor(ctx, in.NodeID, in.UserID, true)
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
			if cur.SubscriptionID == nil && in.SubscriptionID != nil && bindTo != nil {
				fields["subscription_id"] = *bindTo
				cur.SubscriptionID = bindTo
			}
			if err := s.repo.UpdateNodeGrantFields(ctx, cur.ID, fields); err != nil {
				return nodeGrantDBErr(err)
			}
			// 还绑在那份用不上的上面（下单后没被用户自己改绑走）才改绑
			if stale != nil && cur.SubscriptionID != nil && *cur.SubscriptionID == stale.from {
				if err := s.rebindNodeGrantLocked(ctx, cur, *stale.to, "node.grant_rebind_renewal"); err != nil {
					return err
				}
				cur.SubscriptionID = stale.to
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
			subID := bindTo
			if in.SubscriptionID == nil && (!held || cur.SubscriptionID == nil || bindTo == nil || *cur.SubscriptionID != *bindTo) {
				subID = nil // 没选的单只沿用过期未翻状态的旧授权绑的那份；锁前锁后对不上就先不绑
			}
			g = model.NodeGrant{
				NodeID: in.NodeID, UserID: in.UserID, SubscriptionID: subID, Source: NodeGrantSourceOrder, Status: NodeGrantActive,
				ExpiresAt: &end, Note: "节点购买 " + in.OrderNo, OrderID: &orderID,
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

// renewalRebind 是续费履约的改绑：from 是原来绑的那份（已过期、冻住的流量用完），to 是改绑去的生效中的那份（已锁）。
type renewalRebind struct {
	from uuid.UUID
	to   *uuid.UUID
}

// staleRenewalTarget 在锁授权之前看要绑的那份（bindTo，已由 purchaseBindTarget 锁住）还能不能用：生效中、或过期但冻住的流量
// 还没用完的照用，回 nil；过期且用完的，找这个用户生效中、能放这个节点的那份（到期最晚的在前，与新买不选时的缺省同一口径），
// 锁住后仍生效就改绑过去；一份都没有回 nil（照旧绑着，报价已先提示过）。
func (s *Service) staleRenewalTarget(ctx context.Context, in NodePurchase, bindTo *uuid.UUID) (*renewalRebind, error) {
	if bindTo == nil {
		return nil, nil
	}
	usable, err := s.bindingUsable(ctx, in.UserID, *bindTo)
	if err != nil || usable {
		return nil, err
	}
	targets, err := s.grantBindTargets(ctx, in.UserID, in.NodeID)
	if err != nil {
		return nil, err
	}
	for _, sum := range targets {
		st, ok, err := s.lockGrantTarget(ctx, in.UserID, sum.ID)
		if err != nil {
			return nil, err
		}
		if ok && st == StateLive {
			id := sum.ID
			return &renewalRebind{from: *bindTo, to: &id}, nil
		}
	}
	return nil, nil
}

// bindingUsable 报告绑在这份上的独立节点此刻能不能用：生效中的能（生效中流量用完只是暂停，下期恢复），
// 已停用的不能，过期的看冻住的最后一期流量用完没有（与名单、扣量同一口径，repo.TrafficExhausted）。
func (s *Service) bindingUsable(ctx context.Context, userID, subID uuid.UUID) (bool, error) {
	m, err := s.loadSub(ctx, subID, &userID, repo.NoLock)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch StateAt(m.Status, m.CurrentPeriodEnd, m.RenewalClosedAt, m.ActivationPending, s.clock()) {
	case StateLive:
		return true, nil
	case StateEnded:
		return false, nil
	}
	exhausted, err := s.repo.TrafficExhausted(ctx, subID, s.clock())
	return !exhausted, err
}

// NodeRenewalUsable 报告续费这个节点之后能不能用（不加锁，报价用）：原来绑的那份能用（bindingUsable），
// 或者名下有生效中、能放这个节点的那份（履约时会改绑过去）就能；都不行时报价提示先续套餐。bound 为空（还没绑）只看后者。
func (s *Service) NodeRenewalUsable(ctx context.Context, userID, nodeID uuid.UUID, bound *uuid.UUID) (bool, error) {
	if bound != nil {
		usable, err := s.bindingUsable(ctx, userID, *bound)
		if err != nil || usable {
			return usable, err
		}
	}
	targets, err := s.grantBindTargets(ctx, userID, nodeID)
	return len(targets) > 0, err
}

// purchaseBindTarget 定节点购买履约绑哪一份并锁住它：下单时选的那份；没选的（00143 之前下的单）沿用这个节点上
// 过期未翻状态的旧授权绑的那份。锁后已停用（终止、分销销毁或续费窗口已关）或不再属于买家的回 nil（不绑）。
// 付款前自然到期、还能续回的照绑：绑着的授权在订阅过期后照常用（grant_only，用户 2026-11-21 定），与先买后到期一样。
// 先锁订阅、再锁授权（ActiveNodeGrantFor），与终止的锁序一致；所以沿用旧绑定时先不加锁读出授权。
func (s *Service) purchaseBindTarget(ctx context.Context, in NodePurchase) (*uuid.UUID, error) {
	target := in.SubscriptionID
	if target == nil {
		rows, err := s.repo.NodeGrantsByUser(ctx, in.UserID)
		if err != nil {
			return nil, err
		}
		for _, g := range rows {
			if g.NodeID == in.NodeID && g.Status == NodeGrantActive {
				target = g.SubscriptionID
				break
			}
		}
	}
	if target == nil {
		return nil, nil
	}
	st, ok, err := s.lockGrantTarget(ctx, in.UserID, *target)
	if err != nil || !ok || st == StateEnded {
		return nil, err
	}
	return target, nil
}

func purchaseAuditData(g model.NodeGrant, nodeID uuid.UUID, orderNo string) map[string]any {
	return map[string]any{"grant_id": g.ID.String(), "node_id": nodeID.String(), "order_no": orderNo, "expires_at": g.ExpiresAt.UTC().Format(time.RFC3339)}
}
