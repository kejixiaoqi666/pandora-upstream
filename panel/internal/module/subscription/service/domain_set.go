// 拉取快照里的订阅域名分组与选取规则：按用户组找组，没分到用缺省组，都没有则回退面板对外地址（由调用方处理）。
// 组内按有效权重（基础权重 × Redis 分数）随机选取（crypto/rand）；
// Surfboard 托管配置取基础权重最高的域名，同权重取排在前面的。

package service

import (
	"context"
	"crypto/rand"
	"math/big"
	"strings"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/repo"
)

// domainSet 是 extras 快照里的一份只读域名分组索引。
type domainSet struct {
	groups      []DomainGroup
	byUserGroup map[uuid.UUID]int
	defaultIdx  int
	// resellerIdx 是分销专用组的下标（没有为 -1）；它不进 byUserGroup、也不会是缺省组，零售用户选不到
	resellerIdx int
	known       map[string]struct{}
}

// newDomainSet 从组列表构建索引；known 收录全部规范化基址。
func newDomainSet(groups []DomainGroup) domainSet {
	d := domainSet{
		groups:      groups,
		byUserGroup: make(map[uuid.UUID]int),
		defaultIdx:  -1,
		resellerIdx: -1,
		known:       make(map[string]struct{}),
	}
	for i, g := range groups {
		if g.IsReseller {
			// 库里 CHECK 与保存校验保证分销组不是缺省组、不分给用户组；这里再跳过一次，零售侧一定选不到它
			if d.resellerIdx < 0 {
				d.resellerIdx = i
			}
			for _, dom := range g.Domains {
				d.known[dom.BaseURL] = struct{}{}
			}
			continue
		}
		if g.IsDefault && d.defaultIdx < 0 {
			d.defaultIdx = i
		}
		for _, ug := range g.UserGroupIDs {
			d.byUserGroup[ug] = i
		}
		for _, dom := range g.Domains {
			d.known[dom.BaseURL] = struct{}{}
		}
	}
	return d
}

// empty 表示没有配置任何组。
func (d domainSet) empty() bool {
	return len(d.groups) == 0
}

// siteFallback 报告有没有零售用户会选不到带域名的组（见 groupFor）：没有缺省组或缺省组没有域名，
// 或分给用户组的组没有域名。这些用户的链接回落到面板对外地址。
func (d domainSet) siteFallback() bool {
	if d.defaultIdx < 0 || len(d.groups[d.defaultIdx].Domains) == 0 {
		return true
	}
	for _, i := range d.byUserGroup {
		if len(d.groups[i].Domains) == 0 {
			return true
		}
	}
	return false
}

// needsUserGroup 为真时拉取侧需要查用户组才能定组（仅有缺省组时可省一次读库）。
func (d domainSet) needsUserGroup() bool {
	return len(d.byUserGroup) > 0
}

// groupFor 按用户组返回对应组；未命中则用缺省组；组内无域名时返回 nil。
func (d domainSet) groupFor(userGroupID *uuid.UUID) *DomainGroup {
	var idx int
	if userGroupID != nil {
		if i, ok := d.byUserGroup[*userGroupID]; ok {
			idx = i
		} else if d.defaultIdx >= 0 {
			idx = d.defaultIdx
		} else {
			return nil
		}
	} else if d.defaultIdx >= 0 {
		idx = d.defaultIdx
	} else {
		return nil
	}
	if idx < 0 || idx >= len(d.groups) || len(d.groups[idx].Domains) == 0 {
		return nil
	}
	return &d.groups[idx]
}

// resellerGroup 返回分销专用组；没有或组内无域名时返回 nil（分销订阅这时不出链接，绝不回落到主域名）。
func (d domainSet) resellerGroup() *DomainGroup {
	if d.resellerIdx < 0 || len(d.groups[d.resellerIdx].Domains) == 0 {
		return nil
	}
	return &d.groups[d.resellerIdx]
}

// groupForSub 是一份订阅该用的组：分销订阅只认分销专用组，其余按用户组（groupFor）。
func (d domainSet) groupForSub(reseller bool, userGroupID *uuid.UUID) *DomainGroup {
	if reseller {
		return d.resellerGroup()
	}
	return d.groupFor(userGroupID)
}

// hostBaseURL 把请求 Host 头规范后匹配已登记基址。
func (d domainSet) hostBaseURL(host string) (string, bool) {
	h := strings.TrimSpace(host)
	h = strings.ToLower(h)
	h = strings.TrimSuffix(h, ":443")
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return "", false
	}
	base := "https://" + h
	if _, ok := d.known[base]; ok {
		return base, true
	}
	return "", false
}

// groupHas 报告 g 里是否登记了 baseURL；g 为 nil 时为假。
func groupHas(g *DomainGroup, baseURL string) bool {
	if g == nil {
		return false
	}
	for _, d := range g.Domains {
		if d.BaseURL == baseURL {
			return true
		}
	}
	return false
}

// baseURLsOf 返回组内全部基址（按组内顺序）。
func baseURLsOf(g *DomainGroup) []string {
	if g == nil {
		return nil
	}
	out := make([]string, len(g.Domains))
	for i, d := range g.Domains {
		out[i] = d.BaseURL
	}
	return out
}

// pickWeighted 按有效权重随机选一个基址；scores 为 nil 时分数当 1。
func pickWeighted(domains []Domain, scores map[string]float64) string {
	if len(domains) == 0 {
		return ""
	}
	if len(domains) == 1 {
		return domains[0].BaseURL
	}
	total := 0.0
	weights := make([]float64, len(domains))
	for i, d := range domains {
		w := d.Weight
		if w < 1 {
			w = 1
		}
		weights[i] = float64(w) * scoreOf(scores, d.BaseURL)
		total += weights[i]
	}
	if total <= 0 {
		return domains[0].BaseURL
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1<<53))
	if err != nil {
		return domains[0].BaseURL
	}
	x := float64(n.Int64()) / float64(1<<53) * total
	var acc float64
	for i, w := range weights {
		acc += w
		if x < acc {
			return domains[i].BaseURL
		}
	}
	return domains[len(domains)-1].BaseURL
}

// stableBaseURL 返回组内基础权重最大的基址，同权重取下标小的。
func stableBaseURL(g *DomainGroup) string {
	if g == nil || len(g.Domains) == 0 {
		return ""
	}
	best := 0
	for i := 1; i < len(g.Domains); i++ {
		if g.Domains[i].Weight > g.Domains[best].Weight {
			best = i
		}
	}
	return g.Domains[best].BaseURL
}

// domainGroupFor 解析用户应使用的订阅域名组（来自 extras 快照）。
func (s *Service) domainGroupFor(ctx context.Context, ex *extrasSnapshot, userID uuid.UUID) (*DomainGroup, error) {
	if ex == nil || ex.domains.empty() {
		return nil, nil
	}
	var ug *uuid.UUID
	if ex.domains.needsUserGroup() {
		id, err := s.users.UserGroupID(ctx, userID)
		if err != nil {
			return nil, err
		}
		ug = id
	}
	return ex.domains.groupFor(ug), nil
}

// domainConfigRows 读整份订阅域名配置。三条 SELECT 要在同一个快照里，否则读的中途碰上后台保存提交，
// 会读到旧组 id 配新域名行，各组变空、链接回落到面板地址 30 秒：
//   - 已在事务里（后台保存先加锁再读；测试的整例事务）就直接读当前事务；
//   - 否则经 s.tx.Do 开一个短事务，第一条语句设成可重复读、只读，再读三张表。
func (s *Service) domainConfigRows(ctx context.Context) (repo.DomainConfigRows, error) {
	if s.repo.InTransaction(ctx) {
		return s.repo.DomainConfig(ctx)
	}
	var rows repo.DomainConfigRows
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.SetSnapshotReadOnly(ctx); err != nil {
			return err
		}
		got, err := s.repo.DomainConfig(ctx)
		if err != nil {
			return err
		}
		rows = got
		return nil
	})
	return rows, err
}

// extrasSource 是拉取快照的读取面：订阅域名配置走 domainConfigRows（同一快照）。
type extrasSource struct{ s *Service }

func (e extrasSource) DomainConfig(ctx context.Context) (repo.DomainConfigRows, error) {
	return e.s.domainConfigRows(ctx)
}
