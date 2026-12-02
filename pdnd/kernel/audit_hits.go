package kernel

import (
	"sort"
	"sync"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

// 审计规则命中计数（批 1e）：分流规则带审计编号（配置文档 routes[].audit）时，连接的首条命中规则是它就给
// (入站, 账号, 审计编号) 计一次。只记编号和次数，不记目标、来源。计数在建上游处做（与访问留证同一个点，
// 嗅探过的连接按嗅探后的结果算），出站照常由规则决定（多半是 block）。
// 计数只在内存里，按入站 tag 分开，上报节拍经 TakeAuditHits 取走并清零；进程重启丢一个节拍的计数。

// maxAuditKeys 是全部入站合计的 (入站, 账号, 审计编号) 条目上限；超了新出现的组合不计（已有的照常累加），丢弃计数。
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
	if s.byTag == nil {
		s.byTag = make(map[string]map[auditKey]uint64)
	}
	m := s.byTag[tag]
	k := auditKey{uid: uid, id: id}
	if _, ok := m[k]; !ok {
		if s.n >= maxAuditKeys {
			s.dropped++
			return
		}
		if m == nil {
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
	s.mu.Unlock()
	if len(m) == 0 {
		return nil
	}
	out := make([]core.AuditHit, 0, len(m))
	for k, v := range m {
		out = append(out, core.AuditHit{UserID: k.uid, AuditID: k.id, Hits: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UserID != out[j].UserID {
			return out[i].UserID < out[j].UserID
		}
		return out[i].AuditID < out[j].AuditID
	})
	return out
}

// countAudit 在建上游处调用：账号已知、首条命中规则带审计编号时计一次。
func (p *routedDataPlane) countAudit(r *Runtime, meta route.Meta) {
	if p.audits == nil || r == nil || meta.UserID <= 0 {
		return
	}
	if id := r.engine.AuditOf(meta); id > 0 {
		p.audits.add(p.tag, meta.UserID, id)
	}
}

// TakeAuditHits 取出并清零 tag 的审计命中计数（core.AuditSource）。
func (c *NativeCore) TakeAuditHits(tag string) []core.AuditHit {
	return c.audits.take(tag)
}

var _ core.AuditSource = (*NativeCore)(nil)
