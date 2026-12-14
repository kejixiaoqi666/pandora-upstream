package service

// 决策引擎（DEF-405）：定时对最近活跃、没有认证成功过的来源做画像，评分达到 severe 的自动建 L4 规则（有效期按重犯次数升级），
// 重犯达到阈值的再提议一条 L5（待人确认）。决策本身是 defprofile.Decide 的纯函数；这里负责取数、豁免、容量限制、落库与审计。
//
// 边界：
//   - 总开关或 L4 开关是 off 时整个引擎不跑（off 就是真的 off）；
//   - 与豁免重叠的来源不建规则；近 7 天在任一节点认证成功过的来源（多半是中转出口）不建规则；共享出口类网络（运营商、移动、教育网）不自动处置；
//   - 一轮最多新建 decideMaxNew 条，在途规则总数不超过 DefenseRuleMax，两道上限都是防止评分误差被放大成大面积封禁；
//   - 自动规则不带操作者，来源标「auto」，证据是画像里分数最高的几项。

import (
	"context"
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
	// decideTrustAge 内在任一节点认证成功过的来源不自动封，只留给人看。中转出口（背后是大量真用户）
	// 只在恰好有事件的那一小时留下成功记录，24 小时画像窗口一滑过就会被当成陌生来源误封。
	decideTrustAge = 7 * 24 * time.Hour
)

// DecideResult 是一轮决策的统计。
type DecideResult struct {
	Skipped    bool // 开关是 off，没有运行
	Candidates int
	Blocked    int // 新建的 L4
	Proposed   int // 新提议的 L5
	Exempt     int // 因为豁免而跳过
	Existing   int // 已经有在途规则
	Trusted    int // 画像窗口外、decideTrustAge 内认证成功过，不自动封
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
	trusted, err := s.repo.DefenseAuthenticatedSources(ctx, now.Add(-decideTrustAge), srcs)
	if err != nil {
		return res, err
	}
	profiles := s.ProfileSources(ctx, srcs)
	sort.SliceStable(srcs, func(i, j int) bool { return profiles[srcs[i]].Score > profiles[srcs[j]].Score })
	live, err := s.countLiveRules(ctx, now)
	if err != nil {
		return res, err
	}
	for _, raw := range srcs {
		prof, ok := profiles[raw]
		if !ok || prof.Band != defprofile.AutoBand {
			continue
		}
		if trusted[raw] {
			res.Trusted++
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
		if res.Blocked >= decideMaxNew || live >= DefenseRuleMax {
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
		created, proposed, err := s.insertAutoRule(ctx, pfx, d, prof, now)
		if err != nil {
			plog.From(ctx).Warn("自动建防御规则失败", zap.Error(err))
			continue
		}
		switch {
		case !created:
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
func (s *Service) insertAutoRule(ctx context.Context, pfx netip.Prefix, d defprofile.Decision, prof defprofile.Result, now time.Time) (created, proposed bool, err error) {
	var madeL4, madeL5 bool
	ev := evidenceJSON(evidenceFrom(prof))
	reason := int16(RuleReasonScore)
	if d.Strikes > 1 {
		reason = RuleReasonRepeat
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		ttl := int32(d.TTL / time.Second) //nolint:gosec // TTL 最长 24 小时，秒数远小于 int32
		id, ok, err := s.repo.InsertDefenseRule(ctx, repo.DefenseRuleRow{
			Prefix: pfx.String(), Level: DefenseLevelTemp, Reason: reason, Origin: RuleOriginAuto, Status: RuleStatusActive,
			Evidence: ev, Strikes: int32(d.Strikes), TTLSeconds: ttl, CreatedAt: now, ExpiresAt: now.Add(d.TTL), ActivatedAt: &now, //nolint:gosec // 封禁次数按 30 天窗口计，是小整数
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
		pttl := int32(defprofile.ProposalTTL / time.Second)
		pid, pok, err := s.repo.InsertDefenseRule(ctx, repo.DefenseRuleRow{
			Prefix: pfx.String(), Level: DefenseLevelLong, Reason: RuleReasonRepeat, Origin: RuleOriginAuto, Status: RuleStatusPending,
			Evidence: ev, Strikes: int32(d.Strikes), TTLSeconds: pttl, CreatedAt: now, ExpiresAt: now.Add(defenseProposalTTL), //nolint:gosec // 封禁次数按 30 天窗口计，是小整数
		})
		if err != nil || !pok {
			return err
		}
		madeL5 = true
		return s.audit.Write(ctx, auditsvc.Event{Action: ActionDefenseRuleAuto, ResourceType: "node_defense_rule",
			Data: map[string]any{"rule_id": pid, "level": DefenseLevelLong, "score": prof.Score, "strikes": d.Strikes, "proposal": true}})
	})
	if err != nil {
		return false, false, err
	}
	return madeL4, madeL5, nil
}
