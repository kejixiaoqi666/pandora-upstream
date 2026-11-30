package service

import (
	"context"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// 溯源抽屉的数据：一个来源 IP 的画像、一个账号的画像，以及一个同时认 IP / 邮箱 / 令牌哈希的搜索。
// 全部是读：拉取日志（31 天）、防御事件（30 天）、规则命中、每日汇总。令牌只露哈希前缀。

const (
	profileDays = 31
	// IP 画像按 ip_hash 查拉取日志，没有索引，只看最近 7 天（31 天的整窗扫描在大表上要几秒到十几秒）
	ipProfileDays = 7
	profileRows   = 5000
	profileTopN   = 50
	profileRecent = 30
	searchLimit   = 10
)

// NetInfo 是来源网络的分类结果。
type NetInfo struct {
	Kind       string
	Confidence string
	ASN        uint32
	ASName     string
	Country    string
	Domestic   bool
}

func netInfo(c ipintel.Class) NetInfo {
	return NetInfo{Kind: string(c.Kind), Confidence: string(c.Confidence), ASN: c.ASN, ASName: c.ASName, Country: c.Country, Domestic: c.Domestic}
}

// Count 是一个名字加次数。
type Count struct {
	Name string
	N    int
}

// DayCount 是一天的次数。
type DayCount struct {
	Day string
	N   int
}

// IPAccount 是一个来源 IP 上出现过的账号。
type IPAccount struct {
	UserID  uuid.UUID
	Email   string
	Pulls   int
	Last    time.Time
	Verdict string // 账号当前的判定，没有为空
}

// IPProfile 是一个来源 IP 的画像。
type GatewayHistoryRef struct {
	SourceID  string
	RequestID *string
	Kind      string
	At        time.Time
	UserID    *uuid.UUID
	IP        string
	Summary   string
}

type IPProfile struct {
	IP             string
	Net            NetInfo
	Pulls          int
	Failures       int
	First          time.Time
	Last           time.Time
	Accounts       []IPAccount
	Families       []Count
	Daily          []DayCount
	Events         []Event
	Listed         string      // allow / deny / 空：订阅范围的名单里有没有这个地址
	Owner          string      // 归属单位（纯真库），没有数据时为空
	Geo            GeoView     // 归属地（国家、省、城市、运营商）；IPv6 与海外 IPv4 由外部库兜底，没有数据时全空
	Node           *NodeIPView // 节点侧：防御现状与用过它的账号；没装配或没有记录为 nil
	GatewayHistory []GatewayHistoryRef
}

func topCounts(m map[string]int, n int) []Count {
	out := make([]Count, 0, len(m))
	for k, v := range m {
		out = append(out, Count{Name: k, N: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func dailyCounts(rows []FetchRow, loc *time.Location) []DayCount {
	m := map[string]int{}
	for _, r := range rows {
		m[r.At.In(loc).Format("2006-01-02")]++
	}
	days := make([]string, 0, len(m))
	for d := range m {
		days = append(days, d)
	}
	sort.Strings(days)
	out := make([]DayCount, 0, len(days))
	for _, d := range days {
		out = append(out, DayCount{Day: d, N: m[d]})
	}
	return out
}

// IPProfileOf 画一个来源 IP：网络性质、拉取次数、出现过的账号、客户端、每天次数、防御事件、历史归档与名单状态。
func (s *Service) IPProfileOf(ctx context.Context, ip string) (IPProfile, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return IPProfile{}, errs.Invalid(map[string]string{"ip": "不是有效的 IP 地址"})
	}
	if s.behavior == nil {
		return IPProfile{}, errs.New(errs.Unavailable)
	}
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return IPProfile{}, errs.Invalid(map[string]string{"ip": "回环地址没有记录真实访客来源，不能据此关联账号"})
	}
	out := IPProfile{IP: addr.String()}
	if s.class != nil {
		out.Net = netInfo(s.class.ClassifySource(ctx, addr))
	}
	if s.owner != nil {
		out.Owner = s.owner.Lookup(addr)
	}
	if s.geo != nil {
		out.Geo = s.geo.Lookup(addr)
	}
	out.Node = s.nodeIPOf(ctx, out.IP)
	rows, err := s.behavior.FetchByIP(ctx, out.IP, s.clock().Add(-ipProfileDays*24*time.Hour), profileRows)
	if err != nil {
		return IPProfile{}, err
	}
	refs, err := s.repo.GatewayHistoryRefsByIP(ctx, out.IP, 100)
	if err != nil {
		return IPProfile{}, err
	}
	for _, ref := range refs {
		out.GatewayHistory = append(out.GatewayHistory, GatewayHistoryRef{SourceID: ref.SourceID, RequestID: ref.RequestID, Kind: ref.Kind, At: ref.At, UserID: ref.UserID, IP: ref.IP, Summary: ref.Summary})
	}
	type acc struct {
		pulls int
		last  time.Time
	}
	accounts := map[uuid.UUID]*acc{}
	families := map[string]int{}
	for _, r := range rows {
		if r.Result == "ok" || r.Result == "expired" {
			out.Pulls++
		} else {
			out.Failures++
		}
		if out.First.IsZero() || r.At.Before(out.First) {
			out.First = r.At
		}
		if r.At.After(out.Last) {
			out.Last = r.At
		}
		families[r.Family]++
		if r.UserID != nil {
			a := accounts[*r.UserID]
			if a == nil {
				a = &acc{}
				accounts[*r.UserID] = a
			}
			a.pulls++
			if r.At.After(a.last) {
				a.last = r.At
			}
		}
	}
	ids := make([]uuid.UUID, 0, len(accounts))
	for id := range accounts {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return accounts[ids[i]].pulls > accounts[ids[j]].pulls })
	if len(ids) > profileTopN {
		ids = ids[:profileTopN]
	}
	emails := s.emailsOf(ctx, ids)
	for _, id := range ids {
		a := IPAccount{UserID: id, Email: emails[id], Pulls: accounts[id].pulls, Last: accounts[id].last}
		if v, err := s.repo.VerdictOf(ctx, id); err == nil && v != nil {
			a.Verdict = v.Verdict
		}
		out.Accounts = append(out.Accounts, a)
	}
	out.Families = topCounts(families, 10)
	out.Daily = dailyCounts(rows, beijing)

	evs, _, err := s.ListEvents(ctx, EventFilter{IP: out.IP, Limit: profileRecent})
	if err != nil {
		return IPProfile{}, err
	}
	out.Events = evs
	sr := s.snap.Load().scopes[ScopeSubscription]
	switch {
	case sr.ipAllow.has(addr):
		out.Listed = ActionAllow
	case sr.ipDeny.has(addr) || sr.ipAutoBan.has(addr):
		out.Listed = ActionDeny
	}
	return out, nil
}

// AccountIP 是账号用过的一个来源。
type AccountIP struct {
	IP    string
	Net   NetInfo
	Pulls int
	Last  time.Time
}

// AccountProfile 是一个账号的画像，含网关历史轻量引用。
type AccountProfile struct {
	UserID         uuid.UUID
	Email          string
	Verdict        *VerdictView
	Cases          []Case
	IPs            []AccountIP
	Families       []Count
	Daily          []PullDay // 长期汇总，最近 90 天
	Recent         []FetchRow
	Node           *NodeUsage        // 节点侧使用；没装配为 nil
	Logins         []LoginSourceView // 登录与注册来源（只有归类结果）
	GatewayHistory []GatewayHistoryRef
}

// AccountProfileOf 画一个账号：判定与命中的规则、案件、用过的来源、客户端、每日拉取、最近的拉取。
func (s *Service) AccountProfileOf(ctx context.Context, userID uuid.UUID) (AccountProfile, error) {
	if s.behavior == nil {
		return AccountProfile{}, errs.New(errs.Unavailable)
	}
	out := AccountProfile{UserID: userID, Email: s.emailOf(ctx, userID)}
	refs, err := s.repo.GatewayHistoryRefsByUser(ctx, userID, 100)
	if err != nil {
		return AccountProfile{}, err
	}
	for _, ref := range refs {
		out.GatewayHistory = append(out.GatewayHistory, GatewayHistoryRef{SourceID: ref.SourceID, RequestID: ref.RequestID, Kind: ref.Kind, At: ref.At, UserID: ref.UserID, IP: ref.IP, Summary: ref.Summary})
	}
	if v, err := s.repo.VerdictOf(ctx, userID); err != nil {
		return AccountProfile{}, err
	} else if v != nil {
		hits, err := s.repo.HitsOf(ctx, userID)
		if err != nil {
			return AccountProfile{}, err
		}
		open, err := s.repo.OpenCaseOf(ctx, []uuid.UUID{userID})
		if err != nil {
			return AccountProfile{}, err
		}
		vv := VerdictView{UserID: userID, Email: out.Email, Verdict: v.Verdict, Score: v.Score, Rules: v.Rules, Strong: v.Strong,
			UpdatedAt: v.UpdatedAt, ReviewedAt: v.ReviewedAt, ReviewedUntil: v.ReviewedUntil, Hits: hitViews(hits)}
		if v.Review != nil {
			vv.Review = *v.Review
		}
		if id, ok := open[userID]; ok {
			vv.OpenCase = &id
		}
		out.Verdict = &vv
	}
	cases, _, err := s.ListCases(ctx, "", &userID, 20, 0)
	if err != nil {
		return AccountProfile{}, err
	}
	out.Cases = cases

	rows, err := s.behavior.FetchByUser(ctx, userID, s.clock().Add(-profileDays*24*time.Hour), profileRows)
	if err != nil {
		return AccountProfile{}, err
	}
	type ipAgg struct {
		pulls int
		last  time.Time
	}
	ips, families := map[string]*ipAgg{}, map[string]int{}
	for _, r := range rows {
		families[r.Family]++
		if r.IP == "" {
			continue
		}
		a := ips[r.IP]
		if a == nil {
			a = &ipAgg{}
			ips[r.IP] = a
		}
		a.pulls++
		if r.At.After(a.last) {
			a.last = r.At
		}
	}
	list := make([]string, 0, len(ips))
	for ip := range ips {
		list = append(list, ip)
	}
	sort.Slice(list, func(i, j int) bool { return ips[list[i]].pulls > ips[list[j]].pulls })
	if len(list) > profileTopN {
		list = list[:profileTopN]
	}
	for _, ip := range list {
		ai := AccountIP{IP: ip, Pulls: ips[ip].pulls, Last: ips[ip].last}
		if addr, err := netip.ParseAddr(ip); err == nil && s.class != nil {
			ai.Net = netInfo(s.class.ClassifySource(ctx, addr))
		}
		out.IPs = append(out.IPs, ai)
	}
	out.Families = topCounts(families, 10)
	if out.Daily, err = s.PullHistory(ctx, userID, 90); err != nil {
		return AccountProfile{}, err
	}
	if len(rows) > profileRecent {
		rows = rows[:profileRecent]
	}
	out.Recent = rows
	out.Node = s.nodeUsageOf(ctx, userID, list)
	out.Logins = s.loginSourcesOf(ctx, userID)
	return out, nil
}

// SearchHit 是搜索的一个结果。
type SearchHit struct {
	Kind  string // ip / account / token
	Key   string // ip 的文本、账号 id、令牌哈希前缀
	Label string
}

// Search 同时认三种输入：IP 地址、邮箱片段、令牌哈希（至少 8 位十六进制前缀，在防御事件里找）。
func (s *Service) Search(ctx context.Context, q string) ([]SearchHit, error) {
	q = strings.TrimSpace(q)
	if len(q) < 2 || len(q) > 200 {
		return nil, errs.Invalid(map[string]string{"q": "输入 2 到 200 个字符"})
	}
	var out []SearchHit
	if addr, err := netip.ParseAddr(q); err == nil {
		out = append(out, SearchHit{Kind: "ip", Key: addr.Unmap().String(), Label: addr.Unmap().String()})
	}
	if len(q) >= 8 && isHex(q) {
		if ev, _, err := s.repo.ListEventsByTokenPrefix(ctx, strings.ToLower(q), searchLimit); err == nil {
			seen := map[string]struct{}{}
			for _, e := range ev {
				if _, dup := seen[e.TokenHash]; dup {
					continue
				}
				seen[e.TokenHash] = struct{}{}
				out = append(out, SearchHit{Kind: "token", Key: e.TokenHash[:12], Label: e.TokenHash[:12] + "…"})
			}
		}
	}
	// 整串是 UUID：按用户 id 找（用户详情、审计、工单里看到的都是它）
	if id, err := uuid.Parse(q); err == nil && s.dir != nil {
		if email, ok := s.emailsOf(ctx, []uuid.UUID{id})[id]; ok {
			out = append(out, SearchHit{Kind: "account", Key: id.String(), Label: email})
		}
		return out, nil
	}
	if len(out) == 0 && s.dir != nil && len(q) >= 3 {
		ids, err := s.dir.IDsByEmail(ctx, q, searchLimit)
		if err != nil {
			return nil, err
		}
		emails := s.emailsOf(ctx, ids)
		for _, id := range ids {
			out = append(out, SearchHit{Kind: "account", Key: id.String(), Label: emails[id]})
		}
	}
	return out, nil
}
