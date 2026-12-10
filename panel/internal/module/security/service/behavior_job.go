package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 后台作业：定时重算账号行为判定、汇总每日拉取。都只读订阅拉取日志，只写 guard 自己的表。

const (
	behaviorEvery   = 10 * time.Minute
	pullDailyEvery  = time.Hour
	behaviorMaxRows = 300000
	// 每日汇总第一次跑时往回补多少天（拉取日志只留 31 天）；之后每次重算最近两天
	pullDailyBackfill = 31
	pullDailyRecent   = 2
	// 超过这么久没被重新命中的规则命中与判定视为过期（账号不再拉取了），清掉
	staleAfter = behaviorWindow
)

// beijing 是汇总用的「一天」：北京时间。
var beijing = time.FixedZone("CST", 8*3600)

// RunBehavior 重算一轮账号行为判定。
func (s *Service) RunBehavior(ctx context.Context) error {
	if s.behavior == nil {
		return nil
	}
	now := s.clock()
	rows, err := s.behavior.FetchRows(ctx, now.Add(-behaviorWindow), behaviorMaxRows)
	if err != nil {
		return err
	}
	facts, err := s.behavior.AccountFacts(ctx, now.Add(-behaviorWindow))
	if err != nil {
		return err
	}
	factOf := make(map[uuid.UUID]AccountFact, len(facts))
	for _, f := range facts {
		factOf[f.UserID] = f
	}

	classOf := map[string]ipintel.Class{}
	classify := func(ip string) ipintel.Class {
		if c, ok := classOf[ip]; ok {
			return c
		}
		var c ipintel.Class
		if addr, err := netip.ParseAddr(ip); err == nil && s.class != nil {
			c = s.class.ClassifySource(ctx, addr)
		}
		classOf[ip] = c
		return c
	}
	// 分销订阅按订阅单独算：分销商把订阅卖给很多客户，并进账号会把全部客户的 IP、设备当成他一个人
	subFacts, err := s.behavior.ResellerSubFacts(ctx, now.Add(-behaviorWindow))
	if err != nil {
		return err
	}
	subFactOf := make(map[uuid.UUID]ResellerSubFact, len(subFacts))
	resellerOwners := map[uuid.UUID]struct{}{}
	for _, f := range subFacts {
		subFactOf[f.SubscriptionID] = f
		resellerOwners[f.OwnerID] = struct{}{}
	}
	bySub := map[uuid.UUID]*acctInput{}

	// 预先一次查出本轮出现的自有机器/中转出口（nodes + node_defense_own_sources），不在后续聚合与共现里重复误加分
	uniqueAddrs := make([]netip.Addr, 0, len(rows)/4+1)
	seenAddr := map[netip.Addr]struct{}{}
	for _, r := range rows {
		if r.IP == "" || SourceQuality(r.IP) == "loopback" {
			continue
		}
		if a, perr := netip.ParseAddr(r.IP); perr == nil {
			a = a.Unmap()
			if _, ok := seenAddr[a]; !ok {
				seenAddr[a] = struct{}{}
				uniqueAddrs = append(uniqueAddrs, a)
			}
		}
	}
	ownAddrMap, err := s.OwnAddrs(ctx, uniqueAddrs)
	if err != nil {
		return err
	}
	isOwnIP := func(raw string) bool {
		a, perr := netip.ParseAddr(raw)
		if perr != nil {
			return false
		}
		return ownAddrMap[a.Unmap()]
	}

	byUser := map[uuid.UUID]*acctInput{}
	ipUsers := map[string]map[uuid.UUID]struct{}{}
	for _, r := range rows {
		if r.UserID == nil || r.IP == "" || SourceQuality(r.IP) == "loopback" {
			continue
		}
		own := isOwnIP(r.IP)
		if r.Reseller {
			if r.SubscriptionID == nil {
				continue
			}
			a := bySub[*r.SubscriptionID]
			if a == nil {
				sf, ok := subFactOf[*r.SubscriptionID]
				a = &acctInput{id: *r.SubscriptionID, fact: AccountFact{UserID: sf.OwnerID, Created: sf.Created, Active: sf.Active, UsedBytes: sf.UsedBytes}, hasFt: ok}
				bySub[*r.SubscriptionID] = a
			}
			a.obs = append(a.obs, obs{
				at: r.At, ip: r.IP, ua: r.UserAgent, family: r.Family,
				ok: r.Result == "ok" || r.Result == "expired", own: own, class: classify(r.IP),
			})
			continue
		}
		a := byUser[*r.UserID]
		if a == nil {
			f, ok := factOf[*r.UserID]
			a = &acctInput{id: *r.UserID, fact: f, hasFt: ok}
			byUser[*r.UserID] = a
		}
		a.obs = append(a.obs, obs{
			at: r.At, ip: r.IP, ua: r.UserAgent, family: r.Family,
			ok: r.Result == "ok" || r.Result == "expired", own: own, class: classify(r.IP),
		})
		if own {
			continue
		}
		nk := sourceNet(r.IP)
		m := ipUsers[nk]
		if m == nil {
			m = map[uuid.UUID]struct{}{}
			ipUsers[nk] = m
		}
		m[*r.UserID] = struct{}{}
	}
	const sharedExitMin = 10
	shared := make(map[string]int, len(ipUsers))
	for nk, m := range ipUsers {
		shared[nk] = len(m)
	}
	markShared := func(m map[uuid.UUID]*acctInput) {
		for _, a := range m {
			for i := range a.obs {
				if shared[sourceNet(a.obs[i].ip)] >= sharedExitMin {
					a.obs[i].shared = true
				}
			}
		}
	}
	markShared(byUser)
	markShared(bySub)

	// 节点侧事实读不到就整轮放弃（下一轮重试）：带着缺失的节点数据去重算，会把已有的节点类命中当成过期清掉
	var nodeFacts map[uuid.UUID]NodeRuleFact
	if s.node != nil {
		if nodeFacts, err = s.node.RuleFacts(ctx); err != nil {
			return err
		}
	}

	// 登录来源与付费状态读不到同样整轮放弃重试
	entry, err := s.entryHits(ctx, now, factOf, byUser)
	if err != nil {
		return err
	}

	evaluated := make([]uuid.UUID, 0, len(byUser))
	var hitRows []model.RuleHit
	var verdicts []model.Verdict
	record := func(id uuid.UUID, hits []Hit) {
		if len(hits) == 0 {
			return
		}
		for _, h := range hits {
			ev, _ := json.Marshal(h.Evidence)
			hitRows = append(hitRows, model.RuleHit{UserID: id, RuleCode: h.Code, Score: h.Score, Evidence: string(ev), FirstSeen: now, LastSeen: now})
		}
		if j := judge(hits); j.Verdict != "" {
			verdicts = append(verdicts, model.Verdict{UserID: id, Verdict: j.Verdict, Score: j.Score, Rules: j.Rules, Strong: j.Strong, UpdatedAt: now})
		}
	}
	// 分销商账号的节点侧事实是他所有客户的设备与流量合在一起，归不到某一份订阅，不拿来判账号
	nodeOf := func(id uuid.UUID) []Hit {
		if _, reseller := resellerOwners[id]; reseller {
			return nil
		}
		return evalNode(nodeFacts[id])
	}
	for id, a := range byUser {
		evaluated = append(evaluated, id)
		record(id, append(append(evalAccount(*a, shared, now), nodeOf(id)...), entry[id]...))
	}
	// 只有节点侧事实、近 7 天没拉过订阅的账号
	for id := range nodeFacts {
		if _, ok := byUser[id]; ok {
			continue
		}
		evaluated = append(evaluated, id)
		record(id, append(nodeOf(id), entry[id]...))
	}
	// 既没拉过订阅、节点上也没有事实，只有登录来源命中的账号
	for id, hits := range entry {
		if _, ok := byUser[id]; ok {
			continue
		}
		if _, ok := nodeFacts[id]; ok {
			continue
		}
		evaluated = append(evaluated, id)
		record(id, hits)
	}
	// 分销商账号一律算「已重算」：上线前按汇总算出的旧命中与判定在这一轮清掉，不等过期
	seen := make(map[uuid.UUID]struct{}, len(evaluated))
	for _, id := range evaluated {
		seen[id] = struct{}{}
	}
	for id := range resellerOwners {
		if _, ok := seen[id]; !ok {
			evaluated = append(evaluated, id)
		}
	}
	verdicts, err = s.mergeGuardV2Verdicts(ctx, now, evaluated, rows, factOf, resellerOwners, isOwnIP, classify, shared, nodeFacts, entry, verdicts)
	if err != nil {
		return err
	}
	if err := replaceInChunks(ctx, s, evaluated, hitRows, func(h model.RuleHit) uuid.UUID { return h.UserID },
		verdicts, func(v model.Verdict) uuid.UUID { return v.UserID }, s.repo.ReplaceRuleHits); err != nil {
		return err
	}

	// 分销订阅：每份各算各的，规则同零售账号；结果落在订阅级的两张表
	subEvaluated := make([]uuid.UUID, 0, len(bySub))
	var subHits []model.SubRuleHit
	var subVerdicts []model.SubVerdict
	for id, a := range bySub {
		subEvaluated = append(subEvaluated, id)
		hits := evalAccount(*a, shared, now)
		if len(hits) == 0 {
			continue
		}
		owner := a.fact.UserID
		for _, h := range hits {
			ev, _ := json.Marshal(h.Evidence)
			subHits = append(subHits, model.SubRuleHit{SubscriptionID: id, OwnerUserID: owner, RuleCode: h.Code, Score: h.Score, Evidence: string(ev), FirstSeen: now, LastSeen: now})
		}
		if j := judge(hits); j.Verdict != "" {
			subVerdicts = append(subVerdicts, model.SubVerdict{SubscriptionID: id, OwnerUserID: owner, Verdict: j.Verdict, Score: j.Score, Rules: j.Rules, Strong: j.Strong, UpdatedAt: now})
		}
	}
	if err := replaceInChunks(ctx, s, subEvaluated, subHits, func(h model.SubRuleHit) uuid.UUID { return h.SubscriptionID },
		subVerdicts, func(v model.SubVerdict) uuid.UUID { return v.SubscriptionID }, s.repo.ReplaceSubRuleHits); err != nil {
		return err
	}
	if err := s.repo.PurgeStaleSubBehavior(ctx, now.Add(-staleAfter)); err != nil {
		return err
	}
	return s.repo.PurgeStaleBehavior(ctx, now.Add(-staleAfter))
}

// behaviorReplaceBatch 是重算结果一次替换多少个对象（账号或分销订阅）。
const behaviorReplaceBatch = 2000

// replaceInChunks 把一轮重算的结果分批换进库，每批一个事务。
// 替换是「删这批对象旧的命中与判定、写新的」：不在事务里的话，删完到写完之间出错或进程退出，这批对象的判定连同
// 人工复核标记（属实 / 误报）就没了，下一轮按没复核过重新判。分批是因为对象数没有上限：IN 列表过长会撞上
// 65535 个参数的限制，一个大事务也会长时间占着这些行。
func replaceInChunks[H, V any](ctx context.Context, s *Service, ids []uuid.UUID,
	hits []H, hitOf func(H) uuid.UUID, verdicts []V, verdictOf func(V) uuid.UUID,
	replace func(context.Context, []uuid.UUID, []H, []V) error,
) error {
	hitsBy := make(map[uuid.UUID][]H, len(ids))
	for _, h := range hits {
		hitsBy[hitOf(h)] = append(hitsBy[hitOf(h)], h)
	}
	verdictBy := make(map[uuid.UUID]V, len(verdicts))
	for _, v := range verdicts {
		verdictBy[verdictOf(v)] = v
	}
	for chunk := range slices.Chunk(ids, behaviorReplaceBatch) {
		var hs []H
		var vs []V
		for _, id := range chunk {
			hs = append(hs, hitsBy[id]...)
			if v, ok := verdictBy[id]; ok {
				vs = append(vs, v)
			}
		}
		if err := s.inTx(ctx, func(ctx context.Context) error { return replace(ctx, chunk, hs, vs) }); err != nil {
			return err
		}
	}
	return nil
}

// RunPullDaily 汇总每日拉取：第一次往回补整个日志保留期，之后每次重算最近两天（含今天）。
func (s *Service) RunPullDaily(ctx context.Context) error {
	if s.behavior == nil {
		return nil
	}
	now := s.clock().In(beijing)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, beijing)
	back := pullDailyRecent - 1
	if latest, err := s.repo.LatestPullDay(ctx); err != nil {
		return err
	} else if latest.IsZero() {
		back = pullDailyBackfill
	}
	from := today.AddDate(0, 0, -back)
	rows, err := s.behavior.FetchDaily(ctx, from, now.Add(time.Minute))
	if err != nil {
		return err
	}
	out := make([]model.PullDaily, 0, len(rows))
	for _, r := range rows {
		out = append(out, model.PullDaily{UserID: r.UserID, Day: r.Day, Pulls: r.Pulls, Failures: r.Failures, IPs: r.IPs})
	}
	return s.repo.UpsertPullDaily(ctx, out)
}

// 两个重作业各自的时限：到点还没跑完就取消，下一轮从头再来（重算结果按批提交，已提交的批留着）。
const (
	behaviorTimeout  = 8 * time.Minute // 比 behaviorEvery 短，一趟不会压到下一趟
	pullDailyTimeout = 30 * time.Minute
)

// startJob 另起协程跑后台循环里的一个重作业（行为判定重算、每日拉取汇总）。它们要读几天的拉取日志、逐账号算，
// 放在循环里同步跑的话，这段时间里事件落库、名单重读、自动封禁、告警全都停着。
// 同一个作业同一时间只跑一趟：上一趟还没完，这一趟跳过。失败只记警告，下一轮再来。
func (s *Service) startJob(ctx context.Context, busy *sync.Mutex, name string, timeout time.Duration, f func(context.Context) error) {
	if !busy.TryLock() {
		plog.From(ctx).Warn("防御后台作业上一趟还没跑完，这一趟跳过", zap.String("job", name))
		return
	}
	go func() {
		defer busy.Unlock()
		jctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		start := time.Now()
		if err := f(jctx); err != nil {
			fields := []zap.Field{zap.String("job", name), zap.Duration("elapsed", time.Since(start)), zap.Error(err)}
			if errors.Is(jctx.Err(), context.DeadlineExceeded) {
				// 超时单独记：一趟跑满时限说明数据量已经接近上限，要看耗时决定是否调时限或分批
				plog.From(ctx).Warn("防御后台作业超时被取消，下一轮从头再来", append(fields, zap.Duration("timeout", timeout))...)
				return
			}
			plog.From(ctx).Warn("防御后台作业失败", fields...)
		}
	}()
}
