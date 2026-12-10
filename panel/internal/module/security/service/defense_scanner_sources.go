package service

// 扫描关联的来源：防御小时汇总里近期出现过扫描类场景的来源。usage 拿它现算设备键摘要，去在线历史里反查哪些订阅用过
// （行为规则的「扫描关联」，见 usage 的 RuleFacts）。
//
// 净化规则（002）：
//   1. 批量调用 OwnAddrs 剔除自有服务器公网 IP 与手动标记的「自己的机器」（node_defense_own_sources）；
//   2. 通过共用出口查询端口过滤近 7 天活跃订阅/账号数 >= 3 的共用出口/中转 IP，保留抑制记录供 Guard v2 证据链展示。

import (
	"context"
	"net/netip"
	"strings"

	"github.com/google/uuid"
	"go.uber.org/zap"

	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

const (
	// 至少这么多条事件才算「被扫描类信号标过」；一轮最多取这么多个来源。
	scannerLinkMinEvents        = 3
	scannerLinkMaxRows          = 2000
	scannerSharedExitMinHolders = 3
)

// scannerScenarios 是算作「扫描类」的场景编号：多端口探测（9）、内核层端口扫描（11）、ClientHello 命中扫描工具指纹（12）。
// 其余场景（握手失败、认证失败等）真用户的网络抖动也会触发，不用来关联账号。
var scannerScenarios = []int16{9, 11, 12}

// SharedExitChecker 报告一批明文来源地址近 days 天各自被哪些活跃订阅共用（共用出口/中转抑制用）。
// 可选端口：未装配时只执行自有地址净化。
type SharedExitChecker interface {
	SharedSourceHolders(ctx context.Context, ips []string, days int) (map[string][]uuid.UUID, error)
}

// UseSharedExitChecker 接上共用出口共现检查端口。
func (s *Service) UseSharedExitChecker(c SharedExitChecker) { s.sharedExit = c }

// ClassifySource 返回来源地址的 IP 情报分类（代理给已注入的 IPClassifier；满足 usage.SourceClassifier 端口）。
func (s *Service) ClassifySource(ctx context.Context, addr netip.Addr) ipintel.Class {
	if s.class == nil {
		return ipintel.Class{}
	}
	return s.class.ClassifySource(ctx, addr)
}

// LastSuppressedScannerSubs 返回最近一轮 ScannerSources 因共用出口被抑制的各订阅关联条数快照。
func (s *Service) LastSuppressedScannerSubs() map[uuid.UUID]int {
	s.suppressedMu.Lock()
	defer s.suppressedMu.Unlock()
	if len(s.suppressedBy) == 0 {
		return nil
	}
	out := make(map[uuid.UUID]int, len(s.suppressedBy))
	for k, v := range s.suppressedBy {
		out[k] = v
	}
	return out
}

// ScannerSources 取近 usagesvc.ScannerLinkDays 天出现过扫描类场景、累计事件不少于 scannerLinkMinEvents 的来源，
// 剔除自有基础设施/手动标记的「自己的机器」以及 >= 3 个订阅共用的公共中转出口。
func (s *Service) ScannerSources(ctx context.Context) ([]usagesvc.ScannerSource, error) {
	rows, err := s.repo.ScannerSources(ctx, s.clock().AddDate(0, 0, -usagesvc.ScannerLinkDays), scannerScenarios, scannerLinkMinEvents, scannerLinkMaxRows)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		s.storeSuppressedSubs(nil)
		return []usagesvc.ScannerSource{}, nil
	}

	parsed := make([]netip.Addr, len(rows))
	addrs := make([]netip.Addr, 0, len(rows))
	for i, r := range rows {
		if a, perr := netip.ParseAddr(strings.TrimSpace(r.Source)); perr == nil {
			a = a.Unmap()
			parsed[i] = a
			addrs = append(addrs, a)
		}
	}
	ownMap, err := s.OwnAddrs(ctx, addrs)
	if err != nil {
		return nil, err
	}

	type cand struct {
		idx int
		ip  string
	}
	cands := make([]cand, 0, len(rows))
	suppressedOwn := 0
	for i, r := range rows {
		if parsed[i].IsValid() && ownMap[parsed[i]] {
			suppressedOwn++
			continue
		}
		cands = append(cands, cand{idx: i, ip: strings.TrimSpace(r.Source)})
	}

	var holdersMap map[string][]uuid.UUID
	if s.sharedExit != nil && len(cands) > 0 {
		ips := make([]string, len(cands))
		for i, c := range cands {
			ips[i] = c.ip
		}
		if hm, herr := s.sharedExit.SharedSourceHolders(ctx, ips, usagesvc.ScannerLinkDays); herr != nil {
			plog.From(ctx).Warn("扫描关联来源查共用出口失败，按未抑制继续", zap.Error(herr))
		} else {
			holdersMap = hm
		}
	}

	suppressedShared := 0
	suppressedBySub := map[uuid.UUID]int{}
	out := make([]usagesvc.ScannerSource, 0, len(cands))
	for _, c := range cands {
		if subs := holdersMap[c.ip]; len(subs) >= scannerSharedExitMinHolders {
			suppressedShared++
			for _, subID := range subs {
				suppressedBySub[subID]++
			}
			continue
		}
		r := rows[c.idx]
		out = append(out, usagesvc.ScannerSource{
			Source:    r.Source,
			Events:    r.Events,
			Scenarios: parseScenarios(r.Scenarios),
			LastSeen:  r.LastSeen,
		})
	}
	s.storeSuppressedSubs(suppressedBySub)

	if suppressedOwn > 0 || suppressedShared > 0 {
		plog.From(ctx).Info("扫描关联来源净化完成",
			zap.Int("raw", len(rows)),
			zap.Int("clean", len(out)),
			zap.Int("suppressed_own", suppressedOwn),
			zap.Int("suppressed_shared", suppressedShared),
		)
	}
	return out, nil
}

func (s *Service) storeSuppressedSubs(m map[uuid.UUID]int) {
	s.suppressedMu.Lock()
	defer s.suppressedMu.Unlock()
	s.suppressedBy = m
}

func parseScenarios(s string) []int {
	var out []int
	for _, p := range strings.Split(s, ",") {
		n := 0
		for _, c := range p {
			if c < '0' || c > '9' {
				n = -1
				break
			}
			n = n*10 + int(c-'0')
		}
		if n > 0 {
			out = append(out, n)
		}
	}
	return out
}
