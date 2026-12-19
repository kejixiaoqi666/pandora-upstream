package service

// 用户详情的防御视图（DEF-701-c）：给定一个账号最近出现过的 IP，回答「这些 IP 在节点上被怎么判过」。
//
// 为什么放在 node：只有它读得到防御上报（node_defense_hourly / node_defense_rules）。
// identity 侧通过一个窄接口调用（app/adapters.go 适配），拿不到别的防御数据。
//
// 隐私：这里按 IP 查，不按用户查。返回的只有「这个 IP 的防御事实」，不含任何账号信息，
// 也不含其他用户的身份——同一出口后面有别的用户时，调用方只看到「这个 IP 上有 N 个账号认证成功过」这种计数。

import (
	"context"
	"net/netip"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/defprofile"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

const (
	// UserDefenseMaxIPs 是一次查询最多处理的 IP 数（用户画像里的 IP 列表本身有上限，这里再兜一层）。
	UserDefenseMaxIPs = 50
)

// UserDefenseSource 是一个 IP 在防御层的现状。
type UserDefenseSource struct {
	// Source 是来源键：IPv4 地址，IPv6 按 /64（与节点上报同口径）
	Source string
	// Risk 是画像（分 + 档 + 证据）；读不到时为 nil
	Risk *defprofile.Result
	// Class 是网络归类
	Class SourceClassView
	// Blocked 表示这个来源当前有生效中的丢弃规则（L4 / L5）
	Blocked bool
	// Level 是规则给它的级别（0 表示没有规则）
	Level int
	// RuleExpiresAt 是规则到期时间（RFC3339）；没有规则时为 nil
	RuleExpiresAt *string
	// Events 是最近 30 天这个来源在节点上的探测事件数
	Events int64
	// LastSeen 是最近一次出现（RFC3339）；没有数据时为空
	LastSeen string
}

// UserDefenseView 是一个用户的防御视图。
type UserDefenseView struct {
	Sources []UserDefenseSource
	// Worst 是这些来源里最高的风险档（空表示没有任何数据）
	Worst string
	// Blocked 是其中当前被封的来源数
	Blocked int
}

// SourceClassView 是网络归类的精简形状（与总览页的 class 同口径）。
type SourceClassView struct {
	Kind       string
	Domestic   bool
	ASN        uint32
	ASName     string
	Country    string
	Confidence string
}

// UserDefense 给一批 IP 算防御视图。读不到的部分按「没有数据」处理，不报错：
// 这是用户详情里的辅助信息，不该因为防御表空着就让整个画像失败。
func (s *Service) UserDefense(ctx context.Context, ips []string) UserDefenseView {
	out := UserDefenseView{Sources: []UserDefenseSource{}}
	keys := make([]string, 0, len(ips))
	seen := map[string]struct{}{}
	for _, raw := range ips {
		if len(keys) >= UserDefenseMaxIPs {
			break
		}
		k := defenseSourceKey(raw)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return out
	}

	risks := s.ProfileSources(ctx, keys)
	rules, err := s.repo.ActiveDefenseRulesForSources(ctx, keys, s.clock().UTC())
	if err != nil {
		plog.From(ctx).Warn("用户防御视图查询生效规则失败", zap.Error(err))
		rules = nil
	}
	counts, err := s.repo.DefenseSourceTotals(ctx, keys)
	if err != nil {
		plog.From(ctx).Warn("用户防御视图查询来源事件合计失败", zap.Error(err))
		counts = nil
	}

	for _, k := range keys {
		row := UserDefenseSource{Source: k}
		if r, ok := risks[k]; ok {
			rr := r
			row.Risk = &rr
			if rr.Band != "" {
				out.Worst = higherBand(out.Worst, string(rr.Band))
			}
		}
		if a, err := netip.ParseAddr(strings.TrimSuffix(k, "/64")); err == nil {
			c := s.classify(ctx, a)
			row.Class = SourceClassView{
				Kind: string(c.Kind), Domestic: c.Domestic, ASN: c.ASN, ASName: c.ASName, Country: c.Country, Confidence: string(c.Confidence),
			}
		}
		if rs := rules[k]; len(rs) > 0 {
			// 取级别最高的那条，同级取到期最晚的（与来源排行一致），同时把到期时间一起带出来（运维最常问「什么时候解封」）
			best := rs[0]
			for _, r := range rs[1:] {
				if r.Level > best.Level || (r.Level == best.Level && r.ExpiresAt.After(best.ExpiresAt)) {
					best = r
				}
			}
			row.Blocked = true
			row.Level = int(best.Level)
			exp := best.ExpiresAt.UTC().Format(time.RFC3339)
			row.RuleExpiresAt = &exp
			out.Blocked++
		}
		if c, ok := counts[sourceTotalsKey(k)]; ok {
			row.Events = c.Events
			row.LastSeen = c.LastSeen
		}
		out.Sources = append(out.Sources, row)
	}
	// 被封的、风险高的排在前面：运维点进用户详情最想先看到的就是这两类
	sort.SliceStable(out.Sources, func(i, j int) bool {
		a, b := out.Sources[i], out.Sources[j]
		if a.Blocked != b.Blocked {
			return a.Blocked
		}
		as, bs := 0, 0
		if a.Risk != nil {
			as = a.Risk.Score
		}
		if b.Risk != nil {
			bs = b.Risk.Score
		}
		return as > bs
	})
	return out
}

// defenseSourceKey 把 IP 规整成节点上报用的来源键：IPv4 原样，IPv6 取 /64 前缀。
// 解析不了（包括空串与域名）返回空串。
func defenseSourceKey(raw string) string {
	a, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}

// sourceTotalsKey 把来源键换成 DefenseSourceTotals 的键：库里的 host(source) 对 IPv6 不带掩码，
// 按 /64 归并过的来源要转回「前缀里的那个地址」，否则 IPv6 永远对不上事件数。
func sourceTotalsKey(key string) string {
	if p, err := netip.ParsePrefix(key); err == nil {
		return p.Masked().Addr().String()
	}
	return key
}

var bandOrder = []defprofile.Band{defprofile.BandLow, defprofile.BandWatch, defprofile.BandElevated, defprofile.BandHigh, defprofile.BandSevere}

// higherBand 返回两个档里更高的那个；空串表示还没有数据。
func higherBand(a, b string) string {
	rank := func(x string) int {
		for i, band := range bandOrder {
			if string(band) == x {
				return i
			}
		}
		return -1
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}
