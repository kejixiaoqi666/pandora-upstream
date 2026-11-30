package defrules

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MaxTableRules 是节点上同时生效的规则条数上限（面板的各个包合并之后）。
const MaxTableRules = 200_000

// 应用规则包的拒绝原因。拒绝时旧表原样保留。
var (
	// ErrStale：seq 不比已应用的大（重发或乱序到达的旧包）。
	ErrStale = errors.New("defrules: 规则包 seq 不比当前的新")
	// ErrNeedSnapshot：增量的 base_seq 不是节点手里的版本，需要面板发快照。
	ErrNeedSnapshot = errors.New("defrules: 增量的 base_seq 与当前版本对不上，需要快照")
	// ErrTableFull：合并后的条数超过节点上限。
	ErrTableFull = errors.New("defrules: 合并后的规则数超过节点上限")
)

// BreakerError 表示断路器拒收：新规则会命中太多近期认证成功过的来源（I4）。
type BreakerError struct {
	Hits, Sources int
	// Sample 是命中的来源里最先遇到的几个（至多 breakerSampleMax 个），写进日志让维护者知道是谁被规则覆盖了。
	Sample []netip.Addr
}

// breakerSampleMax 是错误里最多带几个命中来源：够定位即可，日志不放大。
const breakerSampleMax = 3

func (e *BreakerError) Error() string {
	msg := fmt.Sprintf("defrules: 断路器拒收：规则会命中 %d 个近期认证成功的来源（共 %d 个）", e.Hits, e.Sources)
	if len(e.Sample) == 0 {
		return msg
	}
	ips := make([]string, len(e.Sample))
	for i, a := range e.Sample {
		ips[i] = a.String()
	}
	return msg + "，例如 " + strings.Join(ips, "、")
}

// Breaker 在换表之前检查候选表。返回错误即拒收。
type Breaker interface {
	Check(candidate *Set, now time.Time) error
}

// AuthBreaker 是按「近期认证成功来源」判断的断路器：命中数占比超过 0.5%（命中数 × 200 > 来源数）就拒收，
// 来源数少时一个命中也会拒收。来源列表为空时没有依据，放行（节点刚启动、还没有认证成功过的来源）。
type AuthBreaker struct {
	// Sources 返回近期认证成功的来源地址（IPv4 /32、IPv6 /64 前缀地址）。
	Sources func() []netip.Addr
}

// Check 实现 Breaker。
func (b AuthBreaker) Check(candidate *Set, now time.Time) error {
	if b.Sources == nil || candidate.Len() == 0 {
		return nil
	}
	src := b.Sources()
	hits := 0
	var sample []netip.Addr
	for _, a := range src {
		if _, ok := candidate.Lookup(a, now); ok {
			hits++
			if len(sample) < breakerSampleMax {
				sample = append(sample, a)
			}
		}
	}
	if hits > 0 && hits*200 > len(src) {
		return &BreakerError{Hits: hits, Sources: len(src), Sample: sample}
	}
	return nil
}

// Table 是节点上一个面板的规则表：串行地应用规则包，换表是原子的，查询无锁。
type Table struct {
	mu    sync.Mutex
	seq   uint64
	rules map[uint64]Entry
	set   atomic.Pointer[Set]
	grey  atomic.Pointer[Set]
}

// NewTable 返回空表。
func NewTable() *Table { return &Table{rules: map[uint64]Entry{}} }

// Current 返回当前的丢弃规则匹配表（L4/L5）；从没应用过包时是空表（不是 nil，但 Len 为 0）。
// 灰名单规则不在里面：更长前缀的灰名单条目不能遮住更短前缀的丢弃规则，所以两类分开存、分开查。
func (t *Table) Current() *Set {
	if s := t.set.Load(); s != nil {
		return s
	}
	return &Set{}
}

// Grey 返回灰名单匹配表（L2/L3，只降级不丢弃）；规则与 Current 一样随换表原子更新。
func (t *Table) Grey() *Set {
	if s := t.grey.Load(); s != nil {
		return s
	}
	return &Set{}
}

func isGreyLevel(level uint8) bool { return level == LevelDegrade || level == LevelTarpit }

// splitEntries 把条目分成丢弃与灰名单两组，各自编成匹配表。
func splitEntries(next map[uint64]Entry) (deny, grey *Set) {
	var d, g []Entry
	for _, e := range next {
		if isGreyLevel(e.Level) {
			g = append(g, e)
		} else {
			d = append(d, e)
		}
	}
	return Compile(d), Compile(g)
}

// Seq 是已应用的最新 seq；没有为 0。
func (t *Table) Seq() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.seq
}

// Entries 返回此刻没过期的规则（副本）。内核层防火墙助手据此生成 deny 集合；顺序不保证。
func (t *Table) Entries(now time.Time) []Entry {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Entry, 0, len(t.rules))
	for _, e := range t.rules {
		if now.Before(e.Deadline) && !isGreyLevel(e.Level) {
			out = append(out, e)
		}
	}
	return out
}

// Result 是一次应用的结果。
type Result struct {
	Seq     uint64
	Rules   int // 合并同前缀之前的有效规则数
	Added   int
	Removed int
}

// Apply 应用一个已验签、已解码的包。now 是节点本机的当前时刻（带单调读数），规则的到期时刻以它为起点。
// 先在副本上算出候选表、过断路器，都通过才原子换表；任何一步失败旧表不动。br 为 nil 表示不设断路器。
func (t *Table) Apply(b Bundle, now time.Time, br Breaker) (Result, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if b.Seq <= t.seq {
		return Result{}, ErrStale
	}
	next := make(map[uint64]Entry, len(t.rules)+len(b.Rules))
	var res Result
	switch b.Kind {
	case Snapshot:
	case Delta:
		if b.BaseSeq != t.seq {
			return Result{}, ErrNeedSnapshot
		}
		for id, e := range t.rules {
			if now.Before(e.Deadline) { // 到期的顺手清掉
				next[id] = e
			}
		}
	default:
		return Result{}, fmt.Errorf("defrules: 未知的包种类 %d", b.Kind)
	}
	for _, r := range b.Rules {
		switch r.Op {
		case Deny, Grey:
			next[r.ID] = Entry{ID: r.ID, Level: r.Level, Prefix: r.Prefix, Reason: r.Reason, Deadline: now.Add(r.TTL)}
			res.Added++
		case Remove:
			if _, ok := next[r.ID]; ok {
				delete(next, r.ID)
				res.Removed++
			}
		}
	}
	if len(next) > MaxTableRules {
		return Result{}, ErrTableFull
	}
	cand, greyCand := splitEntries(next)
	if br != nil {
		if err := br.Check(cand, now); err != nil {
			return Result{}, err
		}
	}
	t.seq, t.rules = b.Seq, next
	t.set.Store(cand)
	t.grey.Store(greyCand)
	res.Seq, res.Rules = b.Seq, len(next)
	return res, nil
}
