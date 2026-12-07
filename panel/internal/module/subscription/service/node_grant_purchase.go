package service

// 独立节点购买落授权（V-84 二期）：商品、价格、能不能买由 node 判断，付款后的履约与持有情况的读在这里（node_grants 属本模块）。
// 没有有效授权就新建（来源 order），已有就在原到期日上顺延一个周期；审计动作沿用 node.grant_purchase / node.grant_renew。
// 履约时原来那份（续费时授权绑的那份、新买时订单上选的那份）锁后用不上（过期或关窗后冻住的流量用完，第 80 项的口径；
// 关窗本身不算，第 97 项；终止、分销销毁的不能用），付了钱也用不上：改放到这个用户生效中、能放这个节点的那份（待拍板第 90 项，Puck 12-01 定 A；新买的同一口径，
// C3 补审），审计 node.grant_rebind_renewal / node.grant_rebind_purchase，订单上记的那份由 order 改成实际放进的。
// 一份生效中的都没有时照旧，报价先提示（NodeRenewalNotice）。原来那份还在生效中、只是最后一期流量用完的不改（第 91 项），报价另提示。

import (
	"bytes"
	"context"
	"errors"
	"slices"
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

// LockNodePurchase 建节点购买单时按锁序加锁：先按 id 顺序一条语句锁齐履约可能用到的订阅（lockNodePurchaseSubs：要放进的那份与
// 能改放过去的各份），再锁买家在这个节点上的有效授权，返回锁后的持有情况（口径同 NodeGrantHolding），由 order 与取价时的比对。
// 返回的 ctx 带着这组锁住的订阅：零应付、全余额单用它在同一事务里当场履约（ApplyNodePurchase），履约只从这组里挑、
// 不再去锁新读到的订阅（C3 第三轮补审：锁住授权之后用户新开一份并改放过去，履约重新枚举去锁它，与改放反序，实测 40P01）。
// 这里有意不看锁后的订阅状态（含找不到）：只为按锁序先锁住。要放进的那份如果刚停用或已不属于买家，由履约在同一把锁下再判，
// 建单这里不因此拒单。
func (s *Service) LockNodePurchase(ctx context.Context, userID, nodeID, subscriptionID uuid.UUID) (context.Context, HeldNodeGrant, bool, error) {
	pl, err := s.lockNodePurchaseSubs(ctx, userID, nodeID, &subscriptionID)
	if err != nil {
		return ctx, HeldNodeGrant{}, false, err
	}
	ctx = context.WithValue(ctx, lockedPurchaseKey{}, lockedPurchase{user: userID, node: nodeID, ids: pl.ids})
	g, held, err := s.nodeGrantHolding(ctx, nodeID, userID, true)
	return ctx, g, held, err
}

// LockNodePurchaseSubs 在节点购买订单结算（SettlePayment）记账锁平台收入科目之前，按 id 升序先锁齐本次履约
// 可能用到的订阅（不锁授权行，保持与删节点退款「平台收入 → 授权」同序），并把这组锁放进 ctx 供同一事务里的
// ApplyNodePurchase 复用，避免与同一订阅的换套餐/加油包/流量重置/续费/叠加结算（订阅 → 平台收入）反序互等（40P01）。
func (s *Service) LockNodePurchaseSubs(ctx context.Context, userID, nodeID uuid.UUID, subscriptionID *uuid.UUID) (context.Context, error) {
	origin, err := s.purchaseOrigin(ctx, NodePurchase{UserID: userID, NodeID: nodeID, SubscriptionID: subscriptionID})
	if err != nil {
		return ctx, err
	}
	pl, err := s.lockNodePurchaseSubs(ctx, userID, nodeID, origin)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, lockedPurchaseKey{}, lockedPurchase{user: userID, node: nodeID, ids: pl.ids}), nil
}

// lockedPurchaseKey 是 ctx 里「建单已锁住的节点购买订阅」的键（LockNodePurchase 写，同一事务里的 ApplyNodePurchase 读）。
type lockedPurchaseKey struct{}

type lockedPurchase struct {
	user, node uuid.UUID
	ids        []uuid.UUID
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
	// SubscriptionID 是下单时选的那份订阅：新建授权绑它；续费时原授权还没绑才绑它，已绑的不动（用不上时见 ApplyNodePurchase 的改放）
	SubscriptionID *uuid.UUID
	// TrafficBytes 是商品此刻的每月流量（00183）；为空 = 不限。新建授权按它设限额、以付款时间为锚点；
	// 续费把限额同步成它（原来不限的从付款时间起锚定新开一期），已用与锚点不动
	TrafficBytes *int64
}

// NodePurchaseApplied 是一次节点购买履约实际给授权加上的那一段：哪条授权、从 Start 到 End（End 即履约后授权的到期时间）。
// order 把它记成这张单的付费段（order_node_periods），删节点退款按它算，后台之后改到期不挪动它。
// SubscriptionID 是授权履约后实际放着的那份（没放进任何一份为 nil）。
type NodePurchaseApplied struct {
	GrantID        uuid.UUID
	Start, End     time.Time
	SubscriptionID *uuid.UUID
}

// ApplyNodePurchase 履约：买家在这个节点上没有有效授权就新建一条（来源 order，到期 = 付款时间 + 一个周期）；
// 已有且未过期就在原到期日上顺延一个周期；已过期但周期任务还没翻状态的当没有。
// 长期有效的授权不动（下单时就拒了，这里只是兜底）。加入调用方（order 履约）的事务。
// 放进哪一份按 purchaseLocks.target：原来那份锁后能用就放它；用不上时改放到生效中的那份并写审计。生效中的一份都没有时，
// 没停用的照放原来那份，停用的不放（节点暂停等改绑）。下单后用户自己改放走的不覆盖。
// 返回实际加上的那一段与授权履约后实际放着的那份（order 记成这张单的付费段，并把订单上记的那份改成它）；
// 授权是长期有效的、什么也没做时第二个返回值为假。
func (s *Service) ApplyNodePurchase(ctx context.Context, in NodePurchase) (NodePurchaseApplied, bool, error) {
	gn, err := s.grantNodesPort()
	if err != nil {
		return NodePurchaseApplied{}, false, err
	}
	price := PriceSnapshot{Interval: in.Interval, IntervalCount: in.IntervalCount}
	var applied NodePurchaseApplied
	var did bool
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		did = false
		origin, err := s.purchaseOrigin(ctx, in)
		if err != nil {
			return err
		}
		// 锁序：订阅按 id 顺序锁齐，最后锁授权（与终止、手工改绑、建单一致）
		pl, err := s.lockNodePurchaseSubs(ctx, in.UserID, in.NodeID, origin)
		if err != nil {
			return err
		}
		if err := s.resolvePurchase(ctx, in, &pl); err != nil {
			return err
		}
		cur, held, err := s.repo.ActiveNodeGrantFor(ctx, in.NodeID, in.UserID, true)
		if err != nil {
			return err
		}
		now := s.now()
		var g model.NodeGrant
		var start time.Time
		switch {
		case held && cur.ExpiresAt == nil:
			return nil
		case held && cur.ExpiresAt.After(now):
			start = *cur.ExpiresAt
			end := PeriodEndFor(start, price)
			fields := map[string]any{"expires_at": end, "order_id": in.OrderID}
			renewTrafficFields(fields, cur, in)
			if err := s.repo.UpdateNodeGrantFields(ctx, cur.ID, fields); err != nil {
				return nodeGrantDBErr(err)
			}
			// 原授权还没放进任何一份（且订单上选了），或还放在原来那份上（下单后没被用户自己改绑走）：按 target 放
			if (cur.SubscriptionID == nil && in.SubscriptionID != nil) || (cur.SubscriptionID != nil && pl.from != nil && *cur.SubscriptionID == *pl.from) {
				to, redirected := pl.target()
				switch {
				case redirected:
					if err := s.rebindNodeGrantLocked(ctx, cur, *to, "node.grant_rebind_renewal"); err != nil {
						return err
					}
					cur.SubscriptionID = to
				case to != nil && cur.SubscriptionID == nil:
					if err := s.repo.UpdateNodeGrantFields(ctx, cur.ID, map[string]any{"subscription_id": *to}); err != nil {
						return nodeGrantDBErr(err)
					}
					cur.SubscriptionID = to
				}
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
			subID, redirected := pl.target()
			// 没选的单（00143 之前下的）只沿用过期未翻状态的旧授权放的那份（purchaseOrigin 读出的就是它）；锁前锁后对不上就先不放
			if in.SubscriptionID == nil && (!held || cur.SubscriptionID == nil || pl.requested == nil || *cur.SubscriptionID != *pl.requested) {
				subID, redirected = nil, false
			}
			start = in.PaidAt
			end := PeriodEndFor(start, price)
			orderID := in.OrderID
			g = model.NodeGrant{
				NodeID: in.NodeID, UserID: in.UserID, SubscriptionID: subID, Source: NodeGrantSourceOrder, Status: NodeGrantActive,
				ExpiresAt: &end, Note: "节点购买 " + in.OrderNo, OrderID: &orderID,
			}
			if in.TrafficBytes != nil {
				anchor := in.PaidAt.UTC().Truncate(time.Microsecond)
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
			if redirected {
				// 新授权直接放进改放到的那份：审计记原来选的与实际放进的（from 是原来选的那份）
				data := purchaseAuditData(g, in.NodeID, in.OrderNo)
				data["from_subscription_id"] = grantIDOrNil(pl.requested)
				data["to_subscription_id"] = subID.String()
				if err := s.audit.Write(ctx, auditsvc.Event{
					Action: "node.grant_rebind_purchase", ResourceType: "user", ResourceID: &in.UserID, Data: data,
				}); err != nil {
					return err
				}
			}
		}
		gn.MarkUsersChanged(ctx)
		applied, did = NodePurchaseApplied{GrantID: g.ID, Start: start, End: *g.ExpiresAt, SubscriptionID: g.SubscriptionID}, true
		return nil
	})
	if err != nil {
		return NodePurchaseApplied{}, false, err
	}
	return applied, did, nil
}

// renewTrafficFields 续费时把授权的流量限额同步成商品此刻的值（00183）：商品不限 → 授权不限（四列清空、已用归零）；
// 原来不限、现在限 → 从付款时间起锚定新开一期；原来就限 → 只改限额，已用、锚点与本期结束都不动（续费不清已用、不挪清零日）。
func renewTrafficFields(fields map[string]any, cur model.NodeGrant, in NodePurchase) {
	switch {
	case in.TrafficBytes == nil:
		fields["traffic_limit"], fields["traffic_anchor"], fields["traffic_period_end"], fields["traffic_used"] = nil, nil, nil, 0
	case cur.TrafficLimit == nil:
		anchor := in.PaidAt.UTC().Truncate(time.Microsecond)
		fields["traffic_limit"], fields["traffic_anchor"], fields["traffic_period_end"], fields["traffic_used"] =
			*in.TrafficBytes, anchor, nextGrantTrafficEnd(anchor, anchor), 0
	default:
		fields["traffic_limit"] = *in.TrafficBytes
	}
}

// purchaseLocks 是节点购买履约前锁住的订阅（lockNodePurchaseSubs）与锁后的判断（resolvePurchase）。
type purchaseLocks struct {
	// requested 是原来那份（锁前定的：订单上选的；没选的遗留单沿用这个节点上旧授权放的那份），为空表示没有
	requested *uuid.UUID
	// from 是锁后仍属于买家的原来那份（不属于了为 nil），fromState 是它锁后的状态
	from      *uuid.UUID
	fromState State
	// locked 是锁住的、属于买家的订阅；ids 是请求加锁的那组 id（升序，建单经 ctx 交给同一事务里的履约）
	locked map[uuid.UUID]bool
	ids    []uuid.UUID
	// fromUsable 为真表示原来那份锁后能用（bindingUsable）；alt 是它用不上时改放过去的那份（锁后仍生效、能放这个节点，到期最晚的）
	fromUsable bool
	alt        *uuid.UUID
}

// target 定这次放进哪一份：原来那份能用就是它；用不上而有 alt 改放到 alt（redirected）；都没有时没停用的照放原来那份
// （过期且用完，与改前一样等用户续套餐或改绑），停用的或已不属于买家的不放。没有原来那份（requested 为空）不放。
func (p purchaseLocks) target() (to *uuid.UUID, redirected bool) {
	switch {
	case p.requested == nil:
		return nil, false
	case p.from != nil && p.fromUsable:
		return p.from, false
	case p.alt != nil:
		return p.alt, true
	case p.from != nil && p.fromState != StateEnded:
		return p.from, false
	}
	return nil, false
}

// purchaseOrigin 是履约的原来那份（不加锁读）：下单时选的那份；没选的（00143 之前下的单）沿用这个节点上旧授权放的那份。
func (s *Service) purchaseOrigin(ctx context.Context, in NodePurchase) (*uuid.UUID, error) {
	if in.SubscriptionID != nil {
		return in.SubscriptionID, nil
	}
	rows, err := s.repo.NodeGrantsByUser(ctx, in.UserID)
	if err != nil {
		return nil, err
	}
	for _, g := range rows {
		if g.NodeID == in.NodeID && g.Status == NodeGrantActive {
			return g.SubscriptionID, nil
		}
	}
	return nil, nil
}

// lockNodePurchaseSubs 按 id 升序一条语句锁住节点购买可能用到的订阅（repo.LockUserSubscriptions，FOR NO KEY UPDATE，与
// lockGrantTarget 同强度）：原来那份，与这个用户名下能放这个节点的各份（grantBindTargets，不加锁读出的候选）。不属于买家的
// （含分销订阅）不锁。锁序：所有订阅按 id 升序（与注销账号同向），再由调用方锁授权行。
// ctx 里带着同一用户、同一节点的建单锁集（LockNodePurchase，零应付单在建单事务里履约）时，只重锁那一组、不再枚举候选：
// 这时授权行已经锁住，再去锁新读到的订阅就与「先锁订阅、后锁授权」反序。
func (s *Service) lockNodePurchaseSubs(ctx context.Context, userID, nodeID uuid.UUID, origin *uuid.UUID) (purchaseLocks, error) {
	pl := purchaseLocks{requested: origin, locked: map[uuid.UUID]bool{}}
	var ids []uuid.UUID
	if prior, ok := ctx.Value(lockedPurchaseKey{}).(lockedPurchase); ok && prior.user == userID && prior.node == nodeID {
		ids = prior.ids
	} else {
		targets, err := s.grantBindTargets(ctx, userID, nodeID)
		if err != nil {
			return pl, err
		}
		ids = make([]uuid.UUID, 0, len(targets)+1)
		if origin != nil {
			ids = append(ids, *origin)
		}
		for _, t := range targets {
			ids = append(ids, t.ID)
		}
		slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
		ids = slices.Compact(ids)
	}
	pl.ids = ids
	rows, err := s.repo.LockUserSubscriptions(ctx, userID, ids)
	if err != nil {
		return pl, subErr(err)
	}
	now := s.clock()
	for _, m := range rows {
		pl.locked[m.ID] = true
		if origin != nil && m.ID == *origin {
			from := m.ID
			pl.from, pl.fromState = &from, StateAt(m.Status, m.CurrentPeriodEnd, m.RenewalClosedAt, m.ActivationPending, now)
		}
	}
	return pl, nil
}

// resolvePurchase 在订阅都锁住之后判断原来那份能不能用，用不上时定 alt：重读一遍候选（状态与套餐资格都按锁住的行，
// 等锁期间换了不合格套餐、停用的不选），只取锁住了的、不是原来那份的第一份（到期最晚的在前，与新买不选时的缺省同口径）。
func (s *Service) resolvePurchase(ctx context.Context, in NodePurchase, pl *purchaseLocks) error {
	if pl.requested == nil {
		return nil
	}
	if pl.from != nil {
		usable, err := s.bindingUsable(ctx, in.UserID, *pl.from, in.TrafficBytes != nil)
		if err != nil {
			return err
		}
		if pl.fromUsable = usable; usable {
			return nil
		}
	}
	targets, err := s.grantBindTargets(ctx, in.UserID, in.NodeID)
	if err != nil {
		return err
	}
	for _, sum := range targets {
		if pl.locked[sum.ID] && sum.ID != *pl.requested {
			id := sum.ID
			pl.alt = &id
			return nil
		}
	}
	return nil
}

// bindingUsable 报告放在这份上的独立节点此刻能不能用，与名单的 grant_only 一支同一个判断（repo.grantOnlyCond）：
//   - 生效中的能（生效中流量用完只是暂停，下期恢复；最后一期用完的也照放、不改，第 91 项，报价另提示）；
//   - 过期的看冻住的最后一期流量用完没有（repo.TrafficExhausted）；
//   - 续费窗口已关的同样只看冻住的流量（买了独立节点，订阅关窗不影响它，第 97 项），但要链接还算数（repo.ClosedLinkUsable）：
//     有有效凭据（关窗时绑着有效授权的不吊销链接，之后授权到期或收回也不吊销），且没有明确终止过（没有一条凭据因后台终止、
//     分销销毁被吊销；d721aa2f 之前后台能给终止过的订阅换链接，留下的有效凭据不算；注销账号吊销的一并算上，防御用）。
//     自然关窗（renewal_window_closed）与换链接（rotated）吊销的不算终止。关窗时没有授权的，链接已吊销，不能用。
//     不看它此刻还有没有有效授权：续费单待付期间授权到期，付款时原来那份照样能用。
//
// metered 为真（买的是带限额的，00183）时不看套餐流量：节点只看自己的流量，过期、关窗的那份冻住的流量用完也照样能用。
func (s *Service) bindingUsable(ctx context.Context, userID, subID uuid.UUID, metered bool) (bool, error) {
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
		ok, err := s.repo.ClosedLinkUsable(ctx, subID, []string{RevokedAdminTerminated, RevokedResellerDestroyed, RevokedAccountDeleted})
		if err != nil || !ok {
			return false, subErr(err)
		}
	}
	if metered {
		return true, nil
	}
	ex, err := s.repo.TrafficExhausted(ctx, subID, s.clock())
	return !ex.Any, err
}

// RenewalNotice 是独立节点续费报价的提示：续了节点也用不上，付款前先提示（用户端文案见前端 quote-schema.ts）。
type RenewalNotice string

const (
	// RenewalUsable 续了能用，不提示
	RenewalUsable RenewalNotice = ""
	// RenewalNoLivePlan 原来放的那份用不上（已停用，或过期且冻住的流量用完）、名下也没有生效中能放这个节点的那份（第 90 项）
	RenewalNoLivePlan RenewalNotice = "no_live_plan"
	// RenewalTrafficUsedUp 原来放的那份还在生效中，但已是到期前最后一期、流量用完（不会再滚动，过期后冻住的也是这一期）：
	// 履约不改放（第 91 项，Puck 12-01 定 A）
	RenewalTrafficUsedUp RenewalNotice = "traffic_used_up"
)

// NodeRenewalNotice 报告续费这个节点之后会不会用不上（不加锁，报价用），口径与履约的 purchaseLocks.target 一致：
// 原来那份生效中，最后一期流量用完回 RenewalTrafficUsedUp，否则能用；不在生效期的按 bindingUsable（冻住的流量没用完能用，
// 关窗本身不算用不上）；用不上（或 bound 为空、不属于买家）时名下有生效中能放这个节点的那份就能用（履约会改放过去），
// 没有回 RenewalNoLivePlan。
//
// metered 为真（商品带每月流量，00183）时节点不用套餐流量：不回 RenewalTrafficUsedUp，冻住的流量用完也算能用。
func (s *Service) NodeRenewalNotice(ctx context.Context, userID, nodeID uuid.UUID, bound *uuid.UUID, metered bool) (RenewalNotice, error) {
	if bound != nil {
		m, err := s.loadSub(ctx, *bound, &userID, repo.NoLock)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return RenewalUsable, err
		}
		if err == nil && StateAt(m.Status, m.CurrentPeriodEnd, m.RenewalClosedAt, m.ActivationPending, s.clock()) == StateLive {
			if metered {
				return RenewalUsable, nil
			}
			ex, err := s.repo.TrafficExhausted(ctx, *bound, s.clock())
			if err != nil || !ex.Any || !ex.UntilEnd {
				return RenewalUsable, err
			}
			return RenewalTrafficUsedUp, nil
		}
		if err == nil {
			usable, err := s.bindingUsable(ctx, userID, *bound, metered)
			if err != nil || usable {
				return RenewalUsable, err
			}
		}
	}
	targets, err := s.grantBindTargets(ctx, userID, nodeID)
	if err != nil || len(targets) > 0 {
		return RenewalUsable, err
	}
	return RenewalNoLivePlan, nil
}

func purchaseAuditData(g model.NodeGrant, nodeID uuid.UUID, orderNo string) map[string]any {
	return map[string]any{"grant_id": g.ID.String(), "node_id": nodeID.String(), "order_no": orderNo, "expires_at": g.ExpiresAt.UTC().Format(time.RFC3339)}
}
