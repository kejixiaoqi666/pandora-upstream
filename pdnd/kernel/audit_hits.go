package kernel

import (
	"cmp"
	"log/slog"
	"slices"
	"sync"

	"github.com/aegispanel/nodeagent/core"
)

// 分流规则审计计数（audit_v1）：规则带审计编号（配置文档 routes[].audit）时，连接的首条命中规则是它就给
// (入站, 账号, 审计编号) 计一次。只记编号和次数，不记目标、来源。计数在建上游处做（与访问留证同一个点），
// 出站照常由规则决定（多半是 block）。计数只在内存里，按入站 tag 分开，上报节拍经 TakeAuditHits 取走并清零；
// 进程重启丢掉还没取走的计数。

// maxAuditKeys 是全部入站合计的 (入站, 账号, 审计编号) 条目上限；超了新出现的组合不计（已有的照常累加），
// 丢掉的次数记在 dropped，下次取走时记一条 Warn（同上报层 node/audit_report.go 的 dropped）。
const maxAuditKeys = 1 << 16

type auditKey struct {
	uid int64
	id  int64
}

type auditStore struct {
	mu      sync.Mutex
	byTag   map[string]map[auditKey]uint64
	n       int
	dropped uint64
}

func (s *auditStore) add(tag string, uid, id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.byTag[tag]
	k := auditKey{uid: uid, id: id}
	if _, ok := m[k]; !ok {
		if s.n >= maxAuditKeys {
			s.dropped++
			return
		}
		if m == nil {
			if s.byTag == nil {
				s.byTag = make(map[string]map[auditKey]uint64)
			}
			m = make(map[auditKey]uint64)
			s.byTag[tag] = m
		}
		s.n++
	}
	m[k]++
}

// take 取出并清零 tag 的计数，按 (账号, 编号) 排序。
func (s *auditStore) take(tag string) []core.AuditHit {
	s.mu.Lock()
	m := s.byTag[tag]
	delete(s.byTag, tag)
	s.n -= len(m)
	dropped := s.dropped
	s.dropped = 0
	s.mu.Unlock()
	if dropped > 0 {
		slog.Warn("审计计数条目超过上限，部分命中次数已丢弃", "次数", dropped, "上限", maxAuditKeys)
	}
	if len(m) == 0 {
		return nil
	}
	out := make([]core.AuditHit, 0, len(m))
	for k, v := range m {
		out = append(out, core.AuditHit{UserID: k.uid, AuditID: k.id, Hits: v})
	}
	slices.SortFunc(out, func(a, b core.AuditHit) int {
		return cmp.Or(cmp.Compare(a.UserID, b.UserID), cmp.Compare(a.AuditID, b.AuditID))
	})
	return out
}

// countAudit 在建上游处调用：audit 是选出站那一次匹配（route.MatchAudit）给的首条命中规则的编号，
// 账号已知、编号非零时计一次。
func (p *routedDataPlane) countAudit(uid, audit int64) {
	if audit <= 0 || uid <= 0 || p.audits == nil {
		return
	}
	p.audits.add(p.tag, uid, audit)
}

// TakeAuditHits 取出并清零 tag 的审计命中计数（core.AuditSource）。
func (c *NativeCore) TakeAuditHits(tag string) []core.AuditHit {
	return c.audits.take(tag)
}

var _ core.AuditSource = (*NativeCore)(nil)
