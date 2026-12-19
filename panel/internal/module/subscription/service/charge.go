package service

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// TrafficCharge 是一笔要记到订阅上的流量：UID 是 subscriptions.node_uid，NodeID 是在哪个节点上用的，
// Bytes 是已按节点倍率折算的计费字节（可以为 0）。
type TrafficCharge struct {
	UID    int64
	NodeID uuid.UUID
	Bytes  int64
}

// ChargeTraffic 在调用方的事务里（ctx 里有事务就加入，没有就自己开）把一批计费流量记到订阅上，返回 uid → 订阅 id（只含找得到订阅的 uid，
// 包括 Bytes 为 0 的）。
//
// 口径：（订阅, 节点）上有带限额的独立节点授权时，这部分记在授权上（00183，用户 2026-12-02 定「给独立节点套餐单独做流量计费」），
// 不扣套餐配额、不进套餐的当日用量；越过限额的那一批整笔记在授权上（宁少扣不多扣）。授权用满、到期或收回后迟到的尾量
// 只在节点也在这份订阅的套餐池里时扣套餐，不在就不扣（splitGrantTails）。
// 其余先扣本期限量配额（剩余含本期送的量，含滚动空窗那一行），不够仍记在配额上；饱和加法；当日用量与配额同一事务。
// 切日与用户端 MyUsage 同为 dayOf + siteLocation。
//
// 锁序：本方法不锁订阅行；授权行按 id → 配额行按 id → 按日用量按订阅 id。调用方（node 的 IngestTraffic）在这之前已按 id 锁住
// 本份上报的节点行，与删节点（节点行 → 授权）同序。
// 同一批按 uid 升序决定怎么分，并发两批（同一组订阅、反序到达）加锁顺序相同，不会交叉死锁；
// 与别的路径（续费、重置先锁订阅再锁配额）若成环，由调用方遇 40P01 / 40001 整笔重试（node 的 IngestTraffic）。
// 不做审计（每分钟一批，留档在 node_traffic_reports）。
func (s *Service) ChargeTraffic(ctx context.Context, charges []TrafficCharge) (map[int64]uuid.UUID, error) {
	byNode := make(map[uidNode]int64, len(charges))
	seen := make(map[int64]struct{}, len(charges))
	for _, c := range charges {
		if c.UID <= 0 {
			continue
		}
		seen[c.UID] = struct{}{}
		k := uidNode{c.UID, c.NodeID}
		byNode[k] = satAdd(byNode[k], max64(c.Bytes, 0))
	}
	if len(seen) == 0 {
		return map[int64]uuid.UUID{}, nil
	}
	uids := make([]int64, 0, len(seen))
	for uid := range seen {
		uids = append(uids, uid)
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })

	var subs map[int64]uuid.UUID
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		var err error
		subs, err = s.repo.SubscriptionIDsByNodeUIDs(ctx, uids)
		if err != nil {
			return subErr(err)
		}
		now := s.clock()
		merged, err := s.chargeGrants(ctx, byNode, subs, now)
		if err != nil {
			return err
		}
		// 宽限期里一份订阅有两个用户号（node_uid 与 grace_node_uid），按订阅并成一项：同一条 upsert 不能两次碰同一行
		items := make([]chargeItem, 0, len(uids))
		at := make(map[uuid.UUID]int, len(uids))
		for _, uid := range uids {
			subID, ok := subs[uid]
			if !ok || merged[uid] <= 0 {
				continue
			}
			if i, dup := at[subID]; dup {
				items[i].Bytes = satAdd(items[i].Bytes, merged[uid])
				continue
			}
			at[subID] = len(items)
			items = append(items, chargeItem{SubID: subID, Bytes: merged[uid]})
		}
		if len(items) == 0 {
			return nil
		}

		// 先读站点时区再锁行，缩短持锁时间
		site, err := s.settings.Site(ctx)
		if err != nil {
			return err
		}
		day := dayOf(now, siteLocation(site.Timezone)).Format(time.DateOnly)

		subIDs := make([]uuid.UUID, 0, len(items))
		for _, it := range items {
			subIDs = append(subIDs, it.SubID)
		}
		rows, err := s.repo.LockTrafficQuotas(ctx, sortedUniqueIDs(subIDs), now)
		if err != nil {
			return subErr(err)
		}
		plan := planTrafficCharges(items, rows)
		if err := s.repo.AddQuotaConsumed(ctx, plan.QuotaAdds); err != nil {
			return subErr(err)
		}
		if err := s.repo.AddUsageDaily(ctx, day, plan.Usage); err != nil {
			return subErr(err)
		}
		// 提交后通知，名单秒级摘掉用尽的人；一批只登记一个钩子（每次通知都会让全部会话重算名单）
		s.notifyRosterBatch(ctx, plan.Exhausted)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return subs, nil
}

// uidNode 是一笔流量的（node_uid, 节点）。
type uidNode struct {
	UID    int64
	NodeID uuid.UUID
}

// chargeGrants 把落在带限额授权节点上的流量记到授权（授权行按 id 加锁），返回剩下要扣套餐的 uid → 字节；
// 因这一批刚用满限额的授权，提交后通知名单摘掉这个节点。
func (s *Service) chargeGrants(ctx context.Context, byNode map[uidNode]int64, subs map[int64]uuid.UUID, now time.Time) (map[int64]int64, error) {
	subIDs := make([]uuid.UUID, 0, len(subs))
	for _, id := range subs {
		subIDs = append(subIDs, id)
	}
	grants, err := s.repo.LockMeteredGrants(ctx, sortedUniqueIDs(subIDs), now)
	if err != nil {
		return nil, subErr(err)
	}
	grantOf := make(map[[2]uuid.UUID]uuid.UUID, len(grants))
	for _, g := range grants {
		grantOf[[2]uuid.UUID{g.SubscriptionID, g.NodeID}] = g.ID
	}
	rest := make(map[int64]int64, len(subs))
	adds := map[uuid.UUID]int64{}
	other := map[uidNode]int64{}
	for k, b := range byNode {
		subID, ok := subs[k.UID]
		if !ok || b <= 0 {
			continue
		}
		if gid, ok := grantOf[[2]uuid.UUID{subID, k.NodeID}]; ok {
			adds[gid] = satAdd(adds[gid], b)
			continue
		}
		other[k] = b
	}
	if err := s.splitGrantTails(ctx, other, subs, now, rest); err != nil {
		return nil, err
	}
	if len(adds) == 0 {
		return rest, nil
	}
	list := make([]repo.GrantTrafficAdd, 0, len(adds))
	for id, b := range adds {
		list = append(list, repo.GrantTrafficAdd{ID: id, Bytes: b})
	}
	sort.Slice(list, func(i, j int) bool { return bytes.Compare(list[i].ID[:], list[j].ID[:]) < 0 })
	full, err := s.repo.AddGrantTraffic(ctx, list, now)
	if err != nil {
		return nil, subErr(err)
	}
	s.notifyRosterBatch(ctx, sortedUniqueIDs(full))
	return rest, nil
}

// grantTailWindow 是带限额的授权到期或收回之后，还按「授权的尾量」分流的时长：节点端封好的流量上报最多重发 48 小时
// （pdnd maxInflightAge），再晚的节点自己丢掉；封报晚于用量本身（断线期间攒着、重连才封）再留一天余量，取面板去重键的
// 保留期 3 天（usage 的 ReportKeyDays，再晚的重发面板也认不出来）。窗口外这个节点上的流量照旧记套餐（同没有授权）。
const grantTailWindow = 72 * time.Hour

// splitGrantTails 把没记到授权上的流量分进 rest（uid → 要扣套餐的字节）。（订阅, 节点）上挂着带限额的授权、而这条授权此刻
// 记不了（已用满，或到期、收回不到 grantTailWindow）时，这部分是授权的尾量：节点在这份订阅的套餐池里（与名单同一套判断：
// 订阅本身按池服务、节点所在的池与套餐绑的池相交且放行属主的组，见 GrantNodes.PlanPoolAdmits）才扣套餐，不在就哪儿都不扣
// （宁少扣不多扣，用户 2026-12-02 定的单独计流量不能让它落到套餐上），只记一条日志。其余照旧扣套餐：没有授权的、
// 不限额授权的（后台手工授权、商品设成不限）。只读授权、订阅与池，不加行锁（锁序不变：授权行仍只在 LockMeteredGrants 按 id 锁）。
func (s *Service) splitGrantTails(ctx context.Context, other map[uidNode]int64, subs map[int64]uuid.UUID, now time.Time, rest map[int64]int64) error {
	if len(other) == 0 {
		return nil
	}
	var subIDs, nodeIDs []uuid.UUID
	for k := range other {
		subIDs = append(subIDs, subs[k.UID])
		nodeIDs = append(nodeIDs, k.NodeID)
	}
	tails, err := s.repo.MeteredGrantTails(ctx, sortedUniqueIDs(subIDs), sortedUniqueIDs(nodeIDs), now, now.Add(-grantTailWindow))
	if err != nil {
		return subErr(err)
	}
	tailOf := make(map[[2]uuid.UUID]bool, len(tails))
	for _, g := range tails {
		tailOf[[2]uuid.UUID{g.SubscriptionID, g.NodeID}] = true
	}
	tail := map[uidNode]int64{}
	for k, b := range other {
		if tailOf[[2]uuid.UUID{subs[k.UID], k.NodeID}] {
			tail[k] = b
			continue
		}
		rest[k.UID] = satAdd(rest[k.UID], b)
	}
	if len(tail) == 0 {
		return nil
	}
	inPool, err := s.tailsInPlanPool(ctx, tail, subs, now)
	if err != nil {
		return err
	}
	var dropped int64
	for k, b := range tail {
		if inPool[k] {
			rest[k.UID] = satAdd(rest[k.UID], b)
			continue
		}
		dropped = satAdd(dropped, b)
	}
	if dropped > 0 {
		plog.From(ctx).Info("独立节点授权用满或刚结束后迟到的流量，节点不在套餐池里，不扣",
			zap.Int("pairs", len(tail)), zap.Int64("bytes", dropped))
	}
	return nil
}

// tailsInPlanPool 判这些（uid, 节点）能不能按套餐池服务：订阅本身按池服务（PoolServed）且节点在套餐池里（GrantNodes.PlanPoolAdmits）。
// 没装配节点端口时一律为假（只会少扣）；生产由 MissingPorts 保证装配。
func (s *Service) tailsInPlanPool(ctx context.Context, tail map[uidNode]int64, subs map[int64]uuid.UUID, now time.Time) (map[uidNode]bool, error) {
	out := make(map[uidNode]bool, len(tail))
	if s.grantNodes == nil {
		return out, nil
	}
	admins, err := s.adminIDs(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(tail))
	for k := range tail {
		ids = append(ids, subs[k.UID])
	}
	rows, err := s.repo.PoolServed(ctx, sortedUniqueIDs(ids), now, admins)
	if err != nil {
		return nil, subErr(err)
	}
	byID := make(map[uuid.UUID]repo.PoolServedRow, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	var keys []uidNode
	var qs []PlanPoolQuery
	for k := range tail {
		r, ok := byID[subs[k.UID]]
		if !ok || !r.Served {
			continue
		}
		keys = append(keys, k)
		qs = append(qs, PlanPoolQuery{NodeID: k.NodeID, UserID: r.UserID, PlanVersionID: r.PlanVersionID, Admin: slices.Contains(admins, r.UserID)})
	}
	if len(qs) == 0 {
		return out, nil
	}
	ok, err := s.grantNodes.PlanPoolAdmits(ctx, qs)
	if err != nil {
		return nil, err
	}
	if len(ok) != len(qs) {
		return nil, errs.Wrap(errs.Internal, fmt.Errorf("subscription: 套餐池判断回了 %d 个结果，应为 %d 个", len(ok), len(qs)))
	}
	for i, k := range keys {
		out[k] = ok[i]
	}
	return out, nil
}
