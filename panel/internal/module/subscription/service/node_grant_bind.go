package service

// 独立节点绑订阅（用户 2026-11-11 定）：一条授权只绑用户的一份订阅，只有这一份的线路与名单里有这个节点，流量记在它上面。
// 买的时候选一份（默认当前那份），之后用户可以自己改绑；只能绑同一个套餐的（节点挂在哪些套餐的商品下，就只能绑这些套餐的订阅；
// 没有商品或有没挂套餐的旧商品时不限套餐），而且要是生效中的套餐（2026-12-02 起一次性套餐也算：用户定「有套餐就能买」，取代 11-11 的「一次性不算」）。
// 带限额的授权（节点购买，00183）单独计流量：只看自己本期的流量，用完只停这个节点、等下次清零，套餐流量用完或套餐到期都不影响它。
// 不限额的（后台手工授权等）流量记在绑的那份上：那份还生效但流量用完时节点暂停（名单里没有它）；那份到期后（续费窗口关闭也一样，第 97 项）
// 节点照常用（node_grants.go 的 grant_only，按冻住的最后一期算流量，用完就停；名单与拉取同一个判断）；
// 绑的那份被后台终止或分销销毁时授权被解绑（terminate.go），节点暂停，等用户改绑。系统只在节点购买履约时改放（node_grant_purchase.go），别处不自动换绑。

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 我的独立节点的状态（用户端显示）。
const (
	// MyNodeGrantActive 节点在用：授权有效、绑的那份可用
	MyNodeGrantActive = "active"
	// MyNodeGrantPaused 授权还在，但没绑（含绑的那份被终止后解绑），或绑的那份还生效但流量用完：节点暂停，等改绑或流量恢复
	MyNodeGrantPaused = "paused"
	// MyNodeGrantEnded 授权已到期或被收回
	MyNodeGrantEnded = "ended"
)

// MyNodeGrant 是用户端「我的独立节点」的一项。
type MyNodeGrant struct {
	ID             uuid.UUID
	NodeName       string
	SubscriptionID *uuid.UUID
	State          string
	Source         string
	ExpiresAt      *time.Time
	// CanRebind 为真表示用户自己能改绑（授权有效、名下有别的合格的订阅）
	CanRebind bool
	// Traffic 是本期流量（00183）；空 = 不限额（流量记在绑的那份上）
	Traffic *GrantTraffic
	// BindTargets 是能改绑过去的订阅 id（不含现在绑的那份）
	BindTargets []uuid.UUID
}

// ErrNodeNeedsTimedPlan 是买家手里没有生效的套餐（用户端原话，不写「订阅」）；order 的独立节点下单取价也用它。
var ErrNodeNeedsTimedPlan = errs.Newf(errs.Conflict, "独立节点要在有生效套餐时购买，请先购买套餐")

// errBindNotEligible 是要绑的那份不合格：用户端原话（不写「订阅」）。
func errBindNotEligible(msg string) *errs.Error {
	e := errs.Newf(errs.ValidationFailed, msg)
	e.Fields = map[string]string{"subscription_id": msg}
	return e
}

// grantBindPlans 是这个节点能绑哪些套餐的订阅（节点挂过的商品所属的套餐，商品表属 catalog）：open 为真不限套餐。
func (s *Service) grantBindPlans(ctx context.Context, nodeID uuid.UUID) (map[uuid.UUID]bool, bool, error) {
	plans, open, err := s.catalog.NodeBindPlans(ctx, nodeID)
	if err != nil {
		return nil, false, err
	}
	set := make(map[uuid.UUID]bool, len(plans))
	for _, p := range plans {
		set[p] = true
	}
	return set, open, nil
}

// grantBindable 报告这份订阅能不能绑这个节点：生效中、套餐在节点能绑的范围里（一次性套餐也算，用户 2026-12-02 定）。
func grantBindable(sum Summary, plans map[uuid.UUID]bool, open bool) bool {
	return sum.State == StateLive && (open || plans[sum.PlanID])
}

// grantServing 报告这份订阅此刻能不能用不限额的授权节点：生效中且流量没用完；不在生效期的（过期，含续费窗口已关，第 97 项）看 grantOnly，
// 即名单 grant_only 一支的判断、再去掉只靠带限额授权进来的（unmeteredGrantOnly：冻住的流量没用完）。零值（授权没绑，或绑的那份不在用户名下）不能用。
// 生效中的管理员豁免这里不管（管理员不设配额）。
func grantServing(sum Summary, grantOnly map[uuid.UUID]bool) bool {
	if sum.ID == uuid.Nil {
		return false
	}
	if sum.State != StateLive {
		return grantOnly[sum.ID]
	}
	return sum.TrafficLimit == nil || sum.TrafficUsed < *sum.TrafficLimit+sum.TrafficBonus
}

// unmeteredGrantOnly 是 grantOnly 里不限额授权也能用的那几份：订阅可能只因同一份上带限额的授权（00183）进了 grant_only，
// 不限额的授权流量记在套餐上，冻住的流量用完时它不能用（与名单的 grantServesCond 同一口径；管理员不看套餐流量）。
func (s *Service) unmeteredGrantOnly(ctx context.Context, userID uuid.UUID, rows []model.NodeGrant, grantOnly map[uuid.UUID]bool, now time.Time) (map[uuid.UUID]bool, error) {
	out := make(map[uuid.UUID]bool, len(grantOnly))
	var admin *bool
	for _, g := range rows {
		if g.TrafficLimit != nil || g.SubscriptionID == nil || !grantOnly[*g.SubscriptionID] {
			continue
		}
		id := *g.SubscriptionID
		if _, done := out[id]; done {
			continue
		}
		ex, err := s.repo.TrafficExhausted(ctx, id, now)
		if err != nil {
			return nil, subErr(err)
		}
		if ex.Any && admin == nil {
			a, err := s.isAdmin(ctx, userID)
			if err != nil {
				return nil, err
			}
			admin = &a
		}
		out[id] = !ex.Any || *admin
	}
	return out, nil
}

// grantBindTargets 是用户名下能绑这个节点的订阅（按到期晚的在前）。
func (s *Service) grantBindTargets(ctx context.Context, userID, nodeID uuid.UUID) ([]Summary, error) {
	plans, open, err := s.grantBindPlans(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	us, err := s.ByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	var out []Summary
	for _, sum := range us.Subscriptions {
		if grantBindable(sum, plans, open) {
			out = append(out, sum)
		}
	}
	slices.SortStableFunc(out, func(a, b Summary) int { return b.PeriodEnd.Compare(a.PeriodEnd) })
	return out, nil
}

// NodeBindTarget 定一次独立节点购买（新买）落到哪一份：requested 非空时校验它属于买家、合格（同时满足商品所属套餐）；
// 为空时取第一份合格的（到期最晚的）。productPlan 是商品挂的套餐（旧商品为 nil）。没有合格的回 Conflict。order 下单时调。
func (s *Service) NodeBindTarget(ctx context.Context, userID, nodeID uuid.UUID, productPlan, requested *uuid.UUID) (uuid.UUID, error) {
	targets, err := s.grantBindTargets(ctx, userID, nodeID)
	if err != nil {
		return uuid.Nil, err
	}
	ok := func(sum Summary) bool { return productPlan == nil || sum.PlanID == *productPlan }
	if requested != nil && *requested != uuid.Nil {
		for _, sum := range targets {
			if sum.ID == *requested && ok(sum) {
				return sum.ID, nil
			}
		}
		return uuid.Nil, errBindNotEligible("这一份不能放这个节点：要选正在用的那份套餐")
	}
	for _, sum := range targets {
		if ok(sum) {
			return sum.ID, nil
		}
	}
	return uuid.Nil, ErrNodeNeedsTimedPlan
}

// MyNodeGrants 列出用户自己的独立节点：有效的在前（再按到期晚的在前），带每条能改绑去哪几份。只列有效的与 30 天内结束的。
func (s *Service) MyNodeGrants(ctx context.Context, userID uuid.UUID) ([]MyNodeGrant, error) {
	rows, err := s.repo.NodeGrantsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	names, err := s.nodeGrantNames(ctx, rows)
	if err != nil {
		return nil, err
	}
	us, err := s.ByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]Summary, len(us.Subscriptions))
	for _, sum := range us.Subscriptions {
		byID[sum.ID] = sum
	}
	now := s.now()
	// 绑着有效授权、不在生效期的那几份，一条 SQL 判名单资格
	var notLive []uuid.UUID
	for _, g := range rows {
		if g.Status == NodeGrantActive && (g.ExpiresAt == nil || g.ExpiresAt.After(now)) && g.SubscriptionID != nil {
			if sum, ok := byID[*g.SubscriptionID]; ok && sum.State != StateLive && !slices.Contains(notLive, sum.ID) {
				notLive = append(notLive, sum.ID)
			}
		}
	}
	grantOnly, err := s.grantOnlyServing(ctx, userID, notLive, now)
	if err != nil {
		return nil, err
	}
	unmeteredOK, err := s.unmeteredGrantOnly(ctx, userID, rows, grantOnly, now)
	if err != nil {
		return nil, err
	}
	out := []MyNodeGrant{}
	seen := map[uuid.UUID]bool{}
	for _, g := range rows {
		live := g.Status == NodeGrantActive && (g.ExpiresAt == nil || g.ExpiresAt.After(now))
		if !live {
			end := g.UpdatedAt
			if g.ExpiresAt != nil {
				end = *g.ExpiresAt
			}
			// 同一节点已有更新的一条（续买后旧的收口）或结束超过 30 天的不列
			if seen[g.NodeID] || now.Sub(end) > 30*24*time.Hour {
				continue
			}
		}
		seen[g.NodeID] = true
		it := MyNodeGrant{ID: g.ID, NodeName: names[g.NodeID], SubscriptionID: g.SubscriptionID, Source: g.Source, ExpiresAt: g.ExpiresAt,
			BindTargets: []uuid.UUID{}, Traffic: grantTrafficOf(g)}
		switch {
		case !live:
			it.State = MyNodeGrantEnded
		case it.Traffic.Exhausted():
			it.State = MyNodeGrantPaused // 本期流量用完，等下次清零
		case it.Traffic != nil:
			// 带限额的只看自己的流量（用户 2026-12-02 定）：绑着名下的一份、那份生效中或在名单的 grant_only 一支里就能用
			it.State = MyNodeGrantPaused
			if g.SubscriptionID != nil {
				if sum, ok := byID[*g.SubscriptionID]; ok && (sum.State == StateLive || grantOnly[sum.ID]) {
					it.State = MyNodeGrantActive
				}
			}
		case g.SubscriptionID != nil && grantServing(byID[*g.SubscriptionID], unmeteredOK):
			it.State = MyNodeGrantActive
		default:
			it.State = MyNodeGrantPaused
		}
		if live {
			plans, open, err := s.grantBindPlans(ctx, g.NodeID)
			if err != nil {
				return nil, err
			}
			for _, sum := range us.Subscriptions {
				if grantBindable(sum, plans, open) && (g.SubscriptionID == nil || sum.ID != *g.SubscriptionID) {
					it.BindTargets = append(it.BindTargets, sum.ID)
				}
			}
			it.CanRebind = len(it.BindTargets) > 0
		}
		out = append(out, it)
	}
	slices.SortStableFunc(out, func(a, b MyNodeGrant) int {
		if (a.State == MyNodeGrantEnded) != (b.State == MyNodeGrantEnded) {
			if a.State == MyNodeGrantEnded {
				return 1
			}
			return -1
		}
		return 0
	})
	return out, nil
}

// BindMyNodeGrant 用户端改绑：把自己的一条有效授权绑到名下另一份合格的订阅。已经绑在这一份上直接返回（不写审计）。
func (s *Service) BindMyNodeGrant(ctx context.Context, userID, grantID, subscriptionID uuid.UUID) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		// 锁序先订阅、后授权行（lockGrantTarget）：先不加锁读出授权做校验，锁住目标订阅，再锁授权行复核
		g, ok, err := s.repo.NodeGrantByID(ctx, grantID)
		if err != nil {
			return err
		}
		if done, err := s.checkMyRebind(g, ok, userID, subscriptionID); done || err != nil {
			return err
		}
		targets, err := s.grantBindTargets(ctx, userID, g.NodeID)
		if err != nil {
			return err
		}
		const notEligible = "这一份不能放这个节点：要选正在用的、同一个套餐的那份"
		if !slices.ContainsFunc(targets, func(sum Summary) bool { return sum.ID == subscriptionID }) {
			return errBindNotEligible(notEligible)
		}
		// 上面读的不加锁：锁住目标再看一次，刚被终止的不绑
		if st, ok, err := s.lockGrantTarget(ctx, userID, subscriptionID); err != nil {
			return err
		} else if !ok || st != StateLive {
			return errBindNotEligible(notEligible)
		}
		g, ok, err = s.repo.LockNodeGrant(ctx, grantID)
		if err != nil {
			return err
		}
		if done, err := s.checkMyRebind(g, ok, userID, subscriptionID); done || err != nil {
			return err
		}
		return s.rebindNodeGrantLocked(ctx, g, subscriptionID, "node.grant_rebind")
	})
}

// checkMyRebind 是用户端改绑对授权的校验，锁前锁后各做一次：不是这个用户的回 NotFound，已到期或收回回 Conflict，
// 已经绑在目标上 done=true（不写不审计）。
func (s *Service) checkMyRebind(g model.NodeGrant, ok bool, userID, subscriptionID uuid.UUID) (bool, error) {
	if !ok || g.UserID != userID {
		return false, errs.New(errs.NotFound)
	}
	if g.Status != NodeGrantActive || (g.ExpiresAt != nil && !g.ExpiresAt.After(s.now())) {
		return false, errs.Newf(errs.Conflict, "这个节点已经到期了，续费后再换")
	}
	return grantBoundTo(g, subscriptionID), nil
}

// rebindNodeGrantLocked 写改绑、审计、推名单纪元（调用方已锁授权行并校验过目标）。
func (s *Service) rebindNodeGrantLocked(ctx context.Context, g model.NodeGrant, subscriptionID uuid.UUID, action string) error {
	gn, err := s.grantNodesPort()
	if err != nil {
		return err
	}
	if err := s.repo.SetNodeGrantSubscription(ctx, g.ID, subscriptionID, s.now()); err != nil {
		return nodeGrantDBErr(err)
	}
	data := nodeGrantAuditData(&g, "")
	data["from_subscription_id"] = grantIDOrNil(g.SubscriptionID)
	data["to_subscription_id"] = subscriptionID.String()
	if err := s.audit.Write(ctx, auditsvc.Event{Action: action, ResourceType: "user", ResourceID: &g.UserID, Data: data}); err != nil {
		return err
	}
	gn.MarkUsersChanged(ctx)
	return nil
}

func grantIDOrNil(id *uuid.UUID) any {
	if id == nil {
		return nil
	}
	return id.String()
}

// lockGrantTarget 锁住要绑独立节点授权的那份订阅（FOR NO KEY UPDATE，与后台终止、分销销毁锁同一行），返回锁后的状态口径；
// 不是这个用户的（含分销订阅）回 ok=false。绑授权的各条路径（用户端改绑、后台建授权与改绑、节点购买履约）都在写之前调它：
// 终止在这把锁下关续费窗口并解绑授权，只有锁后再判断，才不会把授权绑回刚终止的订阅（绑回去它会以 grant_only 回到名单）。
// 锁序：所有路径一律先锁订阅、后锁授权行（终止、分销销毁先锁订阅再解绑授权；节点购买的建单与履约经 lockNodePurchaseSubs
// 按 id 顺序一条语句锁齐原来那份与能改放过去的各份，再锁授权；用户端与后台改绑先不加锁读出授权、调它、再 LockNodeGrant 复核；
// 零应付单在建单事务里履约，只重锁建单那一组，不锁新读到的订阅）。不许在已锁授权行之后再锁新的订阅：与履约、终止交叉时会死锁。
func (s *Service) lockGrantTarget(ctx context.Context, userID, subID uuid.UUID) (State, bool, error) {
	m, err := s.loadSub(ctx, subID, &userID, repo.ForNoKeyUpdate)
	if errors.Is(err, ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return StateAt(m.Status, m.CurrentPeriodEnd, m.RenewalClosedAt, m.ActivationPending, s.clock()), true, nil
}

// checkAdminGrantBind 后台给授权指定订阅：只要属于这个用户、还没彻底停用（管理员可以绑一次性或已到期的，按自己的判断）。
// 在事务里调：目标订阅锁到提交（lockGrantTarget）。
func (s *Service) checkAdminGrantBind(ctx context.Context, userID uuid.UUID, subscriptionID *uuid.UUID) error {
	if subscriptionID == nil {
		return nil
	}
	st, ok, err := s.lockGrantTarget(ctx, userID, *subscriptionID)
	if err != nil {
		return err
	}
	if !ok {
		return grantInvalid("subscription_id", "这一份不是这个用户的")
	}
	if st == StateEnded {
		return grantInvalid("subscription_id", "这一份已经停用，不能再绑")
	}
	return nil
}
