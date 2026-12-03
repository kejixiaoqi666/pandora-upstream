package service

import (
	"context"
	"net/netip"
	"sort"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 安全中心首页的「被拦最多」排行（2026-11-13，用户「做第 3 步」：今天拦了多少、按原因排行、被拦最多的账号和 IP、没确认的告警，点数字跳明细）。
// 合计与原因用现成的 Overview（小时汇总）；这里只补两张排行，读 guard_events（事件落库时同一来源一分钟内去重，所以是「事件条数」不是请求数）。
const (
	topHitsLimit = 10
	// topTokenScan 是排行先取多少个令牌再认主人、并到账号上；与 subscription 一次认主人的上限同值
	topTokenScan = 500
)

// rankVerdicts 是排行算进去的处置：命中规则的都算（与总览的「命中」同口径），只观察的不算。
var rankVerdicts = []string{VerdictWouldBlock, VerdictBlocked, VerdictWouldHoneypot, VerdictHoneypot, VerdictChallenged}

// TopIP 是排行里的一个来源 IP。
type TopIP struct {
	IP   string
	Geo  string
	Hits int64
	Last time.Time
}

// TopAccount 是排行里的一个账号：名下令牌的命中合计。
type TopAccount struct {
	UserID uuid.UUID
	Email  string
	Hits   int64
	Last   time.Time
	// Tokens 是这个账号有几个令牌被拦过（换过链接的旧链接也算）
	Tokens int
}

// TopHits 是一个时间窗里的两张排行。
type TopHits struct {
	Hours    int
	IPs      []TopIP
	Accounts []TopAccount
	// UnknownTokenHits 是带了令牌但认不出主人的命中条数（扫描器乱猜的链接居多），只算排行扫过的那些令牌
	UnknownTokenHits int64
}

// TopHits 读最近 hours 小时被拦最多的来源 IP 与账号。认主人、补邮箱尽力而为：读失败只少了账号排行，不让整个请求失败。
func (s *Service) TopHits(ctx context.Context, hours int) (TopHits, error) {
	if hours < 1 || hours > 24*30 {
		return TopHits{}, errs.Invalid(map[string]string{"hours": "填 1 到 720"})
	}
	since := s.clock().Add(-time.Duration(hours) * time.Hour)
	out := TopHits{Hours: hours, IPs: []TopIP{}, Accounts: []TopAccount{}}
	ips, err := s.repo.TopHitIPs(ctx, since, rankVerdicts, topHitsLimit)
	if err != nil {
		return TopHits{}, err
	}
	for _, r := range ips {
		row := TopIP{IP: r.Key, Hits: r.N, Last: r.Last}
		if addr, err := netip.ParseAddr(r.Key); err == nil && s.geo != nil {
			row.Geo = s.geo.Lookup(addr.Unmap()).Display
		}
		out.IPs = append(out.IPs, row)
	}
	tokens, err := s.repo.TopHitTokens(ctx, since, rankVerdicts, topTokenScan)
	if err != nil {
		return TopHits{}, err
	}
	out.Accounts, out.UnknownTokenHits = s.rankAccounts(ctx, tokens)
	return out, nil
}

// rankAccounts 把令牌的命中按主人合并成账号排行；端口没接或认主人失败时只回认不出的条数。
func (s *Service) rankAccounts(ctx context.Context, tokens []repo.HitCount) ([]TopAccount, int64) {
	var unknown int64
	if len(tokens) == 0 {
		return []TopAccount{}, 0
	}
	owners := map[string]uuid.UUID{}
	if s.blockedSubs != nil {
		hexes := make([]string, 0, len(tokens))
		for _, t := range tokens {
			hexes = append(hexes, t.Key)
		}
		m, err := s.blockedSubs.TokenOwners(ctx, hexes)
		if err != nil {
			plog.From(ctx).Warn("拦截排行认令牌主人失败", zap.Error(err))
		} else {
			owners = m
		}
	}
	byUser := map[uuid.UUID]*TopAccount{}
	for _, t := range tokens {
		id, ok := owners[t.Key]
		if !ok {
			unknown += t.N
			continue
		}
		a := byUser[id]
		if a == nil {
			a = &TopAccount{UserID: id}
			byUser[id] = a
		}
		a.Hits += t.N
		a.Tokens++
		if t.Last.After(a.Last) {
			a.Last = t.Last
		}
	}
	rows := make([]TopAccount, 0, len(byUser))
	for _, a := range byUser {
		rows = append(rows, *a)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Hits != rows[j].Hits {
			return rows[i].Hits > rows[j].Hits
		}
		if !rows[i].Last.Equal(rows[j].Last) {
			return rows[i].Last.After(rows[j].Last)
		}
		return rows[i].UserID.String() < rows[j].UserID.String()
	})
	if len(rows) > topHitsLimit {
		rows = rows[:topHitsLimit]
	}
	if s.dir != nil && len(rows) > 0 {
		ids := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			ids = append(ids, r.UserID)
		}
		if emails, err := s.dir.Emails(ctx, ids); err != nil {
			plog.From(ctx).Warn("拦截排行补邮箱失败", zap.Error(err))
		} else {
			for i := range rows {
				rows[i].Email = emails[rows[i].UserID]
			}
		}
	}
	return rows, unknown
}
