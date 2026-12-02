package service

import (
	"context"
	"net/netip"
	"sort"
	"strconv"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

// FetchIP 是时间窗内一个来源 IP 的拉取次数。
type FetchIP struct {
	IP      string
	Fetches int
}

// FetchSource 取订阅拉取日志里按来源 IP 聚合的头部（明文 IP）。subscription 经 app 的适配器满足。
type FetchSource interface {
	FetchIPs(ctx context.Context, since time.Time, limit int) ([]FetchIP, error)
}

// UseFetchSource 接上拉取日志。
func (s *Service) UseFetchSource(f FetchSource) { s.fetches = f }

// 分析最多看这么多个来源 IP（按拉取次数从多到少）；取满了就算「被截断」。
const analysisIPLimit = 5000

// Bucket 是一组来源的合计。
type Bucket struct {
	Key     string
	Name    string
	IPs     int
	Fetches int
}

// Analysis 是订阅来源的 IP 归属分析。
type Analysis struct {
	Days      int
	IPs       int
	Fetches   int
	Truncated bool
	Kinds     []Bucket // 来源网络性质：住宅宽带、机房、移动网络……
	Regions   []Bucket // 大陆 / 境外 / 内网 / 未知
	TopASNs   []Bucket
	Countries []Bucket
}

// Analyze 把最近 days 天订阅拉取的来源 IP 逐个归类再汇总：网络性质、大陆与境外、头部 AS 与国家。
func (s *Service) Analyze(ctx context.Context, days int) (Analysis, error) {
	if days < 1 || days > 30 {
		return Analysis{}, errs.Invalid(map[string]string{"days": "填 1 到 30"})
	}
	if s.fetches == nil || s.class == nil {
		return Analysis{}, errs.New(errs.Unavailable)
	}
	rows, err := s.fetches.FetchIPs(ctx, s.clock().Add(-time.Duration(days)*24*time.Hour), analysisIPLimit)
	if err != nil {
		return Analysis{}, err
	}
	out := Analysis{Days: days, Truncated: len(rows) >= analysisIPLimit}
	kinds, regions, asns, countries := map[string]*Bucket{}, map[string]*Bucket{}, map[string]*Bucket{}, map[string]*Bucket{}
	add := func(m map[string]*Bucket, key, name string, fetches int) {
		b := m[key]
		if b == nil {
			b = &Bucket{Key: key, Name: name}
			m[key] = b
		}
		b.IPs++
		b.Fetches += fetches
	}
	for _, r := range rows {
		addr, err := netip.ParseAddr(r.IP)
		if err != nil {
			continue
		}
		cl := s.class.ClassifySource(ctx, addr)
		out.IPs++
		out.Fetches += r.Fetches
		add(kinds, string(cl.Kind), "", r.Fetches)
		switch {
		case cl.Kind == ipintel.KindPrivate:
			add(regions, "private", "", r.Fetches)
		case cl.Domestic:
			add(regions, "domestic", "", r.Fetches)
		case cl.Country == "" && cl.ASN == 0:
			add(regions, "unknown", "", r.Fetches)
		default:
			add(regions, "overseas", "", r.Fetches)
		}
		if cl.ASN != 0 {
			add(asns, strconv.FormatUint(uint64(cl.ASN), 10), cl.ASName, r.Fetches)
		}
		if cl.Country != "" {
			add(countries, cl.Country, "", r.Fetches)
		}
	}
	out.Kinds, out.Regions = sorted(kinds, 0), sorted(regions, 0)
	out.TopASNs, out.Countries = sorted(asns, 10), sorted(countries, 10)
	return out, nil
}

// sorted 按拉取次数从多到少排；limit > 0 时只留头部。
func sorted(m map[string]*Bucket, limit int) []Bucket {
	out := make([]Bucket, 0, len(m))
	for _, b := range m {
		out = append(out, *b)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Fetches != out[j].Fetches {
			return out[i].Fetches > out[j].Fetches
		}
		return out[i].Key < out[j].Key
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
