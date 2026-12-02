package service

import (
	"bytes"
	"context"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/repo"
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
// 不扣套餐配额、不进套餐的当日用量；越过限额的那一批整笔记在授权上（宁少扣不多扣）。授权用满后（名单摘掉前迟到的上报，
// 或节点同时在套餐池里、经套餐连上的）记回套餐。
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
		items := make([]chargeItem, 0, len(uids))
		for _, uid := range uids {
			if subID, ok := subs[uid]; ok && merged[uid] > 0 {
				items = append(items, chargeItem{SubID: subID, Bytes: merged[uid]})
			}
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
	for k, b := range byNode {
		subID, ok := subs[k.UID]
		if !ok || b <= 0 {
			continue
		}
		if gid, ok := grantOf[[2]uuid.UUID{subID, k.NodeID}]; ok {
			adds[gid] = satAdd(adds[gid], b)
			continue
		}
		rest[k.UID] = satAdd(rest[k.UID], b)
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
