package service

import (
	"context"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 配置模拟：拿最近几天（最多 14 天，拉取日志按时间窗扫描，窗口越大越慢）的订阅拉取日志，按一份拟用的设置（加现有名单）逐条重放，数一数会有多少请求被处置、涉及多少来源和账号。
// 切到拦截或收紧阈值之前先看一眼，比「观察 7 天看事件」直接。
//
// 重放的是订阅范围，网站入口没有历史可放。两处和线上判定不同，结果是估计：
//   - 每分钟上限按日志里的时间戳在内存里数同一来源同一分钟的请求，线上是 Redis 限流；
//   - 令牌名单要明文令牌的哈希，日志里没有，所以令牌名单不参与重放（IP、UA、来源网络、评分、限速都参与）。

const (
	simMaxRows = 200000
	simTopN    = 20
	// 评分里「同一令牌 24 小时内的不同来源 IP 数」的统计窗口，与线上 HLL 一致
	simDistinctWindow = 24 * time.Hour
)

// SimBucket 是按原因汇总的一行。
type SimBucket struct {
	Reason string
	Count  int
}

// SimSource 是受影响最多的来源。
type SimSource struct {
	IP       string
	Count    int
	Reason   string
	Accounts int
}

// SimResult 是一次模拟的结果。
type SimResult struct {
	Days          int
	Rows          int  // 重放了多少条请求
	Truncated     bool // 日志超过上限，只重放了最近的一部分
	Pass          int
	Observe       int
	WouldHoneypot int
	WouldBlock    int
	IPs           int // 被处置（拦或假订阅）的不同来源数
	Accounts      int // 被处置的请求里涉及的不同账号数（认证过的才算）
	ByReason      []SimBucket
	Top           []SimSource
}

// Simulate 按 in 这份设置重放最近 days 天（1 到 14）的订阅拉取。
func (s *Service) Simulate(ctx context.Context, in Settings, days int) (SimResult, error) {
	if days < 1 || days > 14 {
		return SimResult{}, errs.Invalid(map[string]string{"days": "填 1 到 14"})
	}
	if fields := validateSettings(withBanDefaults(in)); len(fields) > 0 {
		return SimResult{}, errs.Invalid(fields)
	}
	if s.behavior == nil {
		return SimResult{}, errs.New(errs.Unavailable)
	}
	rules, err := s.repo.AllRules(ctx, s.clock())
	if err != nil {
		return SimResult{}, err
	}
	snap := buildSnapshot(model.Settings{
		Mode: in.Mode, SubIPPerMinute: in.SubIPPerMinute, BlockDatacenter: in.BlockDatacenter, BlockScanner: in.BlockScanner,
		ScoreObserve: in.ScoreObserve, ScoreHoneypot: in.ScoreHoneypot, ScoreBlock: in.ScoreBlock, SubDailyPullLimit: in.SubDailyPullLimit,
	}, rules)
	// 名单拦截与线上同口径：自家精确地址沿用线上快照的。宽的 ownIPs 不带过来，模拟里自家来源照常判机房与限流
	// （线上对自家出口按 2 倍额度限流，模拟没有这一档，宁可多算拦截量也不少算）
	if live := s.snap.Load(); live != nil {
		snap.ownExact = live.ownExact
	}
	rows, err := s.behavior.FetchRows(ctx, s.clock().Add(-time.Duration(days)*24*time.Hour), simMaxRows)
	if err != nil {
		return SimResult{}, err
	}
	out := simulateRows(ctx, s, snap, rows)
	out.Days = days
	out.Truncated = len(rows) >= simMaxRows
	return out, nil
}

type simWindow struct {
	start time.Time
	ips   map[string]struct{}
}

type simDayKey struct {
	user uuid.UUID
	day  string
}

type simAffected struct {
	count    int
	reason   string
	accounts map[uuid.UUID]struct{}
}

// simulateRows 是重放本体：rows 按时间从旧到新。
func simulateRows(ctx context.Context, s *Service, snap *snapshot, rows []FetchRow) SimResult {
	var out SimResult
	sr := snap.scopes[ScopeSubscription]
	pol := snap.policy[ScopeSubscription]
	scoring := snap.scoreObserve > 0 || snap.scoreHoneypot > 0 || snap.scoreBlock > 0
	perMinute := map[string]int{}
	var minuteKey int64 = -1
	// 每日额度按令牌计；拉取日志里没有令牌，这里按账号近似（一个账号多份订阅时会多算，偏保守地多报影响）
	perDay := map[simDayKey]int{}
	windows := map[uuid.UUID]*simWindow{}
	byReason := map[string]int{}
	affected := map[string]*simAffected{}
	accounts := map[uuid.UUID]struct{}{}

	for _, r := range rows {
		addr, err := netip.ParseAddr(r.IP)
		if r.IP == "" || err != nil {
			continue
		}
		out.Rows++
		ua := strings.ToLower(r.UserAgent)
		if m := r.At.Unix() / 60; m != minuteKey {
			minuteKey = m
			clear(perMinute)
		}
		perMinute[sourceNet(r.IP)]++
		pulls := 0
		if r.UserID != nil && snap.dailyPullLimit > 0 {
			k := simDayKey{user: *r.UserID, day: r.At.In(beijing).Format(time.DateOnly)}
			perDay[k]++
			pulls = perDay[k]
		}

		distinct := 0
		if r.UserID != nil && scoring {
			w := windows[*r.UserID]
			if w == nil || r.At.Sub(w.start) > simDistinctWindow {
				w = &simWindow{start: r.At, ips: map[string]struct{}{}}
				windows[*r.UserID] = w
			}
			w.ips[r.IP] = struct{}{}
			distinct = len(w.ips)
		}

		reason, kind := "", kindBlock
		uaTrusted := containsAny(ua, sr.uaAllow)
		lc := &lazyClass{s: s, addr: addr}
		isOwn := snap.ownIPs != nil && addr.IsValid() && snap.ownIPs.has(addr)
		if !sr.ipAllow.has(addr) {
			switch {
			case snap.ipDenied(sr, addr):
				reason = ReasonIPDeny
			case sr.ipAutoBan.has(addr):
				reason = ReasonAutoBan
			case !uaTrusted && containsAny(ua, sr.uaDeny):
				reason = ReasonUADeny
			case r.UserID != nil && strings.TrimSpace(ua) == "":
				reason = ReasonEmptyUA
			case r.UserID != nil && !uaTrusted && isLinkPreview(ua):
				reason = ReasonLinkPreview
			}
			if reason == "" && !isOwn && s.class != nil && (pol.blockDC || pol.blockScanner) {
				reason, _ = s.classReason(ctx, pol, lc)
			}
			if reason == "" && snap.dailyPullLimit > 0 && pulls > snap.dailyPullLimit {
				reason = ReasonDailyQuota
			}
			if reason == "" && pol.ipPerMin > 0 && !isOwn && perMinute[sourceNet(r.IP)] > pol.ipPerMin {
				reason = ReasonRateIP
			}
			if reason == "" && scoring {
				reason, _, kind = s.scoreReason(ctx, snap, r.UserAgent, uaTrusted, addr, lc, distinct, isOwn)
			}
		}
		switch {
		case reason == "":
			out.Pass++
			continue
		case kind == kindObserve:
			out.Observe++
			continue
		case kind == kindHoneypot:
			out.WouldHoneypot++
		default:
			out.WouldBlock++
		}
		byReason[reason]++
		a := affected[r.IP]
		if a == nil {
			a = &simAffected{reason: reason, accounts: map[uuid.UUID]struct{}{}}
			affected[r.IP] = a
		}
		a.count++
		if r.UserID != nil {
			a.accounts[*r.UserID] = struct{}{}
			accounts[*r.UserID] = struct{}{}
		}
	}

	out.IPs, out.Accounts = len(affected), len(accounts)
	for reason, n := range byReason {
		out.ByReason = append(out.ByReason, SimBucket{Reason: reason, Count: n})
	}
	sort.Slice(out.ByReason, func(i, j int) bool {
		if out.ByReason[i].Count != out.ByReason[j].Count {
			return out.ByReason[i].Count > out.ByReason[j].Count
		}
		return out.ByReason[i].Reason < out.ByReason[j].Reason
	})
	for ip, a := range affected {
		out.Top = append(out.Top, SimSource{IP: ip, Count: a.count, Reason: a.reason, Accounts: len(a.accounts)})
	}
	sort.Slice(out.Top, func(i, j int) bool {
		if out.Top[i].Count != out.Top[j].Count {
			return out.Top[i].Count > out.Top[j].Count
		}
		return out.Top[i].IP < out.Top[j].IP
	})
	if len(out.Top) > simTopN {
		out.Top = out.Top[:simTopN]
	}
	return out
}
