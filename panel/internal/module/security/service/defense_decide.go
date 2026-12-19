package service

// 决策引擎（DEF-405）：定时对最近活跃、没有认证成功过的来源做画像，评分达到 severe 的自动建 L4 规则（有效期按重犯次数升级），
// 重犯达到阈值的再提议一条 L5（待人确认）。决策本身是 defprofile.Decide 的纯函数；这里负责取数、豁免、容量限制、落库与审计。
//
// 边界：
//   - 总开关或 L4 开关是 off 时整个引擎不跑（off 就是真的 off）；
//   - 与豁免重叠的来源不建规则；共享出口类网络（运营商、移动、教育网）不自动处置；
//   - 近 decideTrustDays 天在任一节点上有用户在线（usage 的在线历史，经共用出口端口查）的来源不自动建 L4：中转出口背后是真用户，
//     成功连接不产生防御事件，只看防御小时表会把它当成陌生来源（xiaobai 12-19 定）。重犯够数的 L5 提议照出，等人确认；
//   - 一轮最多新建 decideMaxNew 条，在途规则总数不超过 DefenseRuleMax，两道上限都是防止评分误差被放大成大面积封禁；
//   - 自动规则不带操作者，来源标「auto」，证据是画像里分数最高的几项。

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/defprofile"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// ActionDefenseRuleAuto 是决策引擎自动建规则的审计动作（前端 ACTION_NAMES 要有同名项）。
const ActionDefenseRuleAuto = "node.defense_rule.auto"

const (
	decideWindow    = 24 * time.Hour
	decideMinEvents = 20 // 窗口内事件数不到这个数的来源不做画像
	decideTopN      = 200
	decideMaxNew    = 50
	decideStrikeAge = 30 * 24 * time.Hour
	decideEvidence  = 6 // 规则里留几条证据
	decideTrustDays = 7 // 近几天有用户在线过的来源不自动封
)

// DecideResult 是一轮决策的统计。
type DecideResult struct {
	Skipped    bool // 开关是 off，没有运行
	Candidates int
	Blocked    int // 新建的 L4
	Proposed   int // 新提议的 L5
	Exempt     int // 因为豁免而跳过
	Existing   int // 已经有在途规则
	Trusted    int // 本该自动封、但近 decideTrustDays 天有用户在线过而没封 L4 的来源（L5 提议照出）
	Shared     int // 共享出口类网络，只留给人看
	Capped     int // 超过本轮或总量上限而没处理
}

func evidenceFrom(r defprofile.Result) []RuleEvidence {
	items := append([]defprofile.Evidence(nil), r.Evidence...)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Points > items[j].Points })
	out := []RuleEvidence{{Code: "score", Points: r.Score, Detail: string(r.Band)}}
	for _, e := range items {
		if e.Points <= 0 || len(out) > decideEvidence {
			continue
		}
		out = append(out, RuleEvidence{Code: e.Code, Points: e.Points, Detail: e.Detail})
	}
	return out
}

func sourcePrefixOf(a netip.Addr) netip.Prefix {
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return netip.PrefixFrom(a, 32)
	}
	return netip.PrefixFrom(a, 64).Masked()
}

func defenseLevelOn(v string) bool { return v == DefenseModeMonitor || v == DefenseModeEnforce }

// DecideDefense 跑一轮决策。节点防御缺省关（迁移 00209：新装和没用过的部署总开关是 off，已经在用的不动）：管理员在后台打开之前，这里每轮都跳过。
func (s *Service) DecideDefense(ctx context.Context) (DecideResult, error) {
	var res DecideResult
	cfg, err := s.DefenseSettings(ctx)
	if err != nil {
		return res, err
	}
	// 只在总开关和 L4 都明确开着（只观察或强制）时才判定；off 和认不出的取值一律跳过，自动封禁不靠「不是 off」放行
	if !defenseLevelOn(cfg.Mode) || !defenseLevelOn(cfg.Level4) {
		res.Skipped = true
		return res, nil
	}
	now := s.clock().UTC().Truncate(time.Microsecond)
	if _, err := s.repo.ExpireDefenseRules(ctx, now); err != nil {
		return res, err
	}
	cands, err := s.repo.DefenseStrangerSources(ctx, now.Add(-decideWindow), decideTopN)
	if err != nil {
		return res, err
	}
	var srcs []string
	for _, r := range cands {
		if r.Events >= decideMinEvents || hasScenario(r.Scenarios, defprofile.ScenarioSynScan) {
			srcs = append(srcs, r.Source)
		}
	}
	res.Candidates = len(srcs)
	if len(srcs) == 0 {
		return res, nil
	}
	profiles := s.ProfileSources(ctx, srcs)
	sort.SliceStable(srcs, func(i, j int) bool { return profiles[srcs[i]].Score > profiles[srcs[j]].Score })
	trusted, err := s.recentlyOnline(ctx, srcs, profiles)
	if err != nil {
		return res, err
	}
	live, err := s.countLiveRules(ctx, now)
	if err != nil {
		return res, err
	}
	for _, raw := range srcs {
		prof, ok := profiles[raw]
		if !ok || prof.Band != defprofile.AutoBand {
			continue
		}
		addr, err := netip.ParseAddr(trimSlash64(raw))
		if err != nil {
			continue
		}
		class := s.classify(ctx, addr)
		pfx := sourcePrefixOf(addr)
		prior, err := s.repo.DefenseRuleStrikes(ctx, pfx.String(), now.Add(-decideStrikeAge))
		if err != nil {
			return res, err
		}
		d := defprofile.Decide(defprofile.Candidate{Result: prof, Kind: class.Kind, PriorStrikes: int(prior)})
		if d.Action != defprofile.ActionBlock {
			if d.Why == defprofile.WhySharedExit {
				res.Shared++
			}
			continue
		}
		spare := trusted[raw]
		if spare {
			res.Trusted++
			if !d.Propose {
				continue
			}
		}
		need := 1 // 这个来源要新建几条：L4，或近期在线过时只建 L5 提议；不在线又够数的 L4 加 L5 两条
		if d.Propose && !spare {
			need = 2
		}
		if res.Blocked+res.Proposed+need > decideMaxNew || live+need > DefenseRuleMax {
			res.Capped++
			continue
		}
		conflict, err := s.exemptionConflict(ctx, pfx)
		if err != nil {
			return res, err
		}
		if conflict != "" {
			res.Exempt++
			continue
		}
		created, proposed, err := s.insertAutoRule(ctx, pfx, d, prof, now, spare)
		if err != nil {
			plog.From(ctx).Warn("自动建防御规则失败", zap.Error(err))
			continue
		}
		switch {
		case spare && proposed:
			res.Proposed++
			live++
		case !created && !proposed:
			res.Existing++
		default:
			res.Blocked++
			live++
			if proposed {
				res.Proposed++
				live++
			}
		}
	}
	if res.Blocked > 0 {
		s.publishQuietly(ctx)
	}
	return res, nil
}

// recentlyOnline 查画像到了自动处置档的候选里，哪些近 decideTrustDays 天在任一节点上有用户在线过（在线历史按设备键归并：
// IPv4 按地址、IPv6 按 /64，与防御上报同口径）。查询失败整轮放弃：不知道是不是真用户时宁可这一轮不封。
// 没接端口（只有测试）时视为都没在线过。
func (s *Service) recentlyOnline(ctx context.Context, srcs []string, profiles map[string]defprofile.Result) (map[string]bool, error) {
	out := map[string]bool{}
	if s.sharedExit == nil {
		return out, nil
	}
	byAddr := map[string]string{}
	var ips []string
	for _, raw := range srcs {
		if profiles[raw].Band != defprofile.AutoBand {
			continue
		}
		ip := trimSlash64(raw)
		byAddr[ip] = raw
		ips = append(ips, ip)
	}
	if len(ips) == 0 {
		return out, nil
	}
	holders, err := s.sharedExit.SharedSourceHolders(ctx, ips, decideTrustDays)
	if err != nil {
		return nil, fmt.Errorf("查候选来源近 %d 天的在线记录: %w", decideTrustDays, err)
	}
	for ip, subs := range holders {
		if raw, ok := byAddr[ip]; ok && len(subs) > 0 {
			out[raw] = true
		}
	}
	return out, nil
}

// hasScenario 判断 DefenseSourceRow.Scenarios（逗号分隔的编号）里有没有 n。内核层判定的端口扫描本身就是确证，
// 一次标记只算一条事件，不能被「窗口内至少 20 条事件」的门槛挡在画像之外。
func hasScenario(list string, n int) bool {
	for _, f := range strings.Split(list, ",") {
		if v, err := strconv.Atoi(strings.TrimSpace(f)); err == nil && v == n {
			return true
		}
	}
	return false
}

func trimSlash64(s string) string {
	if n := len(s); n > 3 && s[n-3:] == "/64" {
		return s[:n-3]
	}
	return s
}

// insertAutoRule 在一个事务里建 L4（以及需要时的 L5 提议）并写审计。已有同前缀同级别的在途规则时 created 为假。
// proposalOnly 为真（近期有用户在线过的来源）时不建 L4，只建 L5 提议，提议记的封禁次数是已有的次数（这次没有封）。
func (s *Service) insertAutoRule(ctx context.Context, pfx netip.Prefix, d defprofile.Decision, prof defprofile.Result, now time.Time, proposalOnly bool) (created, proposed bool, err error) {
	var madeL4, madeL5 bool
	ev := evidenceJSON(evidenceFrom(prof))
	reason := int16(RuleReasonScore)
	if d.Strikes > 1 {
		reason = RuleReasonRepeat
	}
	strikes := int32(d.Strikes) //nolint:gosec // 封禁次数按 30 天窗口计，是小整数
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if proposalOnly {
			strikes--
			return s.proposeLongBan(ctx, pfx, d, prof, ev, strikes, now, &madeL5)
		}
		ttl := int32(d.TTL / time.Second) //nolint:gosec // TTL 最长 24 小时，秒数远小于 int32
		id, ok, err := s.repo.InsertDefenseRule(ctx, repo.DefenseRuleRow{
			Prefix: pfx.String(), Level: DefenseLevelTemp, Reason: reason, Origin: RuleOriginAuto, Status: RuleStatusActive,
			Evidence: ev, Strikes: strikes, TTLSeconds: ttl, CreatedAt: now, ExpiresAt: now.Add(d.TTL), ActivatedAt: &now,
		})
		if err != nil || !ok {
			return err
		}
		madeL4 = true
		if err := s.audit.Write(ctx, auditsvc.Event{Action: ActionDefenseRuleAuto, ResourceType: "node_defense_rule",
			Data: map[string]any{"rule_id": id, "level": DefenseLevelTemp, "score": prof.Score, "strikes": d.Strikes, "ttl_seconds": ttl}}); err != nil {
			return err
		}
		if !d.Propose {
			return nil
		}
		return s.proposeLongBan(ctx, pfx, d, prof, ev, strikes, now, &madeL5)
	})
	if err != nil {
		return false, false, err
	}
	return madeL4, madeL5, nil
}

// proposeLongBan 在调用方的事务里建一条待确认的 L5 提议并写审计；已有同前缀的在途 L5 时什么都不做。
func (s *Service) proposeLongBan(ctx context.Context, pfx netip.Prefix, d defprofile.Decision, prof defprofile.Result, ev string, strikes int32, now time.Time, made *bool) error {
	if !d.Propose {
		return nil
	}
	pttl := int32(defprofile.ProposalTTL / time.Second)
	pid, ok, err := s.repo.InsertDefenseRule(ctx, repo.DefenseRuleRow{
		Prefix: pfx.String(), Level: DefenseLevelLong, Reason: RuleReasonRepeat, Origin: RuleOriginAuto, Status: RuleStatusPending,
		Evidence: ev, Strikes: strikes, TTLSeconds: pttl, CreatedAt: now, ExpiresAt: now.Add(defenseProposalTTL),
	})
	if err != nil || !ok {
		return err
	}
	*made = true
	return s.audit.Write(ctx, auditsvc.Event{Action: ActionDefenseRuleAuto, ResourceType: "node_defense_rule",
		Data: map[string]any{"rule_id": pid, "level": DefenseLevelLong, "score": prof.Score, "strikes": strikes, "proposal": true}})
}
