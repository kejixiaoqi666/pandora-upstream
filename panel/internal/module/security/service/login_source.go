package service

import (
	"context"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 账号登录与注册来源（V-76）：登录、注册成功时在内存里用离线库把来源 IP 归类，只落「运营商号、国家、网络性质、
// 是否大陆、次数、首末次」，不存 IP 也不存 IP 的哈希。给「境外注册付款后无使用」「登录地与订阅拉取地对不上」两条规则用。
// 防撑表：缓冲里最多 loginBufferCap 个键；每个账号最多留 loginMaxPerUser 个来源，新来源超出就丢；保留 loginRetention。

const (
	loginBufferCap  = 2000
	loginMaxPerUser = 8
	loginRetention  = 90 * 24 * time.Hour
)

type loginKey struct {
	user    uuid.UUID
	asn     int64
	country string
}

type loginAgg struct {
	kind        string
	domestic    bool
	registered  bool
	hits        int
	first, last time.Time
}

// PaidSource 告诉规则哪些账号付过钱；order 经 app 的适配器满足。可选：没装配时「境外注册付款后无使用」不跑。
type PaidSource interface {
	PaidUsers(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error)
}

// UsePaid 接上付费账号查询。
func (s *Service) UsePaid(p PaidSource) { s.paid = p }

// countryOf 取来源的国家：ASN 表里的国家码；没有而 ip2region 说是大陆的，记 CN。
func countryOf(c ipintel.Class) string {
	if c.Country != "" {
		return c.Country
	}
	if c.Domestic {
		return "CN"
	}
	return ""
}

// NoteAccountSource 记一次账号登录（registration 为 true 是注册）的来源，来源 IP 取自 ctx 里的请求信息。
// 只动进程内缓冲；没接 IP 归类、来源认不出的什么都不做。
func (s *Service) NoteAccountSource(ctx context.Context, userID uuid.UUID, registration bool) {
	meta := reqmeta.From(ctx)
	if s.class == nil || userID == uuid.Nil || meta.Ops {
		return
	}
	addr, err := netip.ParseAddr(meta.IP)
	if err != nil {
		return
	}
	c := s.class.ClassifySource(ctx, addr)
	country := countryOf(c)
	if c.ASN == 0 && country == "" {
		return
	}
	now := s.clock()
	k := loginKey{user: userID, asn: int64(c.ASN), country: country}
	s.lmu.Lock()
	defer s.lmu.Unlock()
	a := s.lsrc[k]
	if a == nil {
		if len(s.lsrc) >= loginBufferCap {
			s.ldropped++
			return
		}
		a = &loginAgg{first: now}
		s.lsrc[k] = a
	}
	a.kind, a.domestic, a.hits, a.last = string(c.Kind), c.Domestic, a.hits+1, now
	a.registered = a.registered || registration
}

// flushLoginSources 把缓冲里的来源落库；每个账号新来源超过上限的丢弃。
func (s *Service) flushLoginSources(ctx context.Context) {
	s.lmu.Lock()
	pending, dropped := s.lsrc, s.ldropped
	s.lsrc, s.ldropped = map[loginKey]*loginAgg{}, 0
	s.lmu.Unlock()
	if len(pending) == 0 {
		return
	}
	seen := map[uuid.UUID]struct{}{}
	var ids []uuid.UUID
	for k := range pending {
		if _, ok := seen[k.user]; !ok {
			seen[k.user] = struct{}{}
			ids = append(ids, k.user)
		}
	}
	existing, err := s.repo.LoginSourceKeys(ctx, ids)
	if err != nil {
		plog.From(ctx).Warn("读取账号登录来源失败，这批丢弃", zap.Error(err))
		return
	}
	rows := make([]repo.LoginSource, 0, len(pending))
	for k, a := range pending {
		have := existing[k.user]
		if have == nil {
			have = map[repo.LoginKey]struct{}{}
			existing[k.user] = have
		}
		rk := repo.LoginKey{ASN: k.asn, Country: k.country}
		if _, ok := have[rk]; !ok {
			if len(have) >= loginMaxPerUser {
				dropped += a.hits
				continue
			}
			have[rk] = struct{}{}
		}
		rows = append(rows, repo.LoginSource{UserID: k.user, ASN: k.asn, Country: k.country, Kind: a.kind, Domestic: a.domestic, Registered: a.registered, Hits: a.hits, FirstAt: a.first, LastAt: a.last})
	}
	if err := s.repo.UpsertLoginSources(ctx, rows); err != nil {
		plog.From(ctx).Warn("账号登录来源落库失败", zap.Int("n", len(rows)), zap.Error(err))
	}
	if dropped > 0 {
		plog.From(ctx).Warn("账号登录来源超过上限，丢弃了一部分", zap.Int("dropped", dropped))
	}
}

// purgeLoginSources 删保留期外的来源。
func (s *Service) purgeLoginSources(ctx context.Context) {
	if _, err := s.repo.PurgeLoginSources(ctx, s.clock().Add(-loginRetention)); err != nil {
		plog.From(ctx).Warn("清理账号登录来源失败", zap.Error(err))
	}
}

// LoginSourceView 是画像里的一个登录或注册来源（只有归类结果，没有 IP）。
type LoginSourceView struct {
	ASN        int64
	Country    string
	Kind       string
	Domestic   bool
	Registered bool
	Hits       int
	FirstAt    time.Time
	LastAt     time.Time
}

// loginSourcesOf 取一个账号记下的登录与注册来源；读失败只记警告、按没有处理（画像其余部分照常给）。
func (s *Service) loginSourcesOf(ctx context.Context, userID uuid.UUID) []LoginSourceView {
	rows, err := s.repo.LoginSourcesOf(ctx, userID)
	if err != nil {
		plog.From(ctx).Warn("读取账号登录来源失败", zap.Error(err))
		return nil
	}
	out := make([]LoginSourceView, 0, len(rows))
	for _, r := range rows {
		out = append(out, LoginSourceView{ASN: r.ASN, Country: r.Country, Kind: r.Kind, Domestic: r.Domestic, Registered: r.Registered, Hits: r.Hits, FirstAt: r.FirstAt, LastAt: r.LastAt})
	}
	return out
}
