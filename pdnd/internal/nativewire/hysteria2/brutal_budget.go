package hysteria2

import (
	"sync"

	"github.com/sagernet/quic-go"
	hyCC "github.com/sagernet/sing-quic/hysteria/congestion"
	"github.com/sagernet/sing/common/logger"
)

// minBrutalShareBPS 是每用户预算平分后的下限（1 Mbps，与 BrutalMinBPS 缺省同一量级）。
// 用户开几十条连接时份额不会一路压到 0，剩下的连接仍能跑起来。
const minBrutalShareBPS = 125000

// brutalBudget 按用户汇总 Brutal 连接的带宽预算：服务端配置的
// bandwidth_cap_mbps 是「每用户总上限」，按该用户当前的连接数平分。
//
// 没有它时 cap 只能按连接算：同一个用户开 N 条连接就是 N 倍 cap，虚报照旧能
// 把整条线路占满（2026-11-11 实测：单连接 cap=50 生效，但两条连接各 50）。
type brutalBudget[U comparable] struct {
	mu    sync.Mutex
	users map[U]map[*brutalMember]struct{}
}

type brutalMember struct {
	mu     sync.Mutex
	conn   *quic.Conn
	base   uint64 // min(客户端声明, 节点上行, cap)：这条连接自己的上限
	allot  uint64 // 当前分到的份额（0 表示还没有算过）
	ctrl   *brutalController
	debug  bool
	logger logger.Logger
}

func newBrutalBudget[U comparable]() *brutalBudget[U] {
	return &brutalBudget[U]{users: make(map[U]map[*brutalMember]struct{})}
}

// join 登记一条新连接，并把这个用户所有连接的份额重算一遍，返回新连接的份额。
// 新连接自己不在 join 里建 sender：调用方拿到份额后再建，避免同一条连接建两次。
func (b *brutalBudget[U]) join(user U, m *brutalMember, capBPS uint64) uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	set := b.users[user]
	if set == nil {
		set = make(map[*brutalMember]struct{})
		b.users[user] = set
	}
	set[m] = struct{}{}
	share := budgetShare(capBPS, len(set))
	for other := range set {
		if other != m {
			other.apply(share)
		}
	}
	m.mu.Lock()
	m.allot = brutalAllot(m.base, share)
	allot := m.allot
	m.mu.Unlock()
	return allot
}

// leave 在连接结束时摘掉登记，剩下的连接按新的连接数重算份额（份额会变大，
// 但控制器只降不升，回升仍走原来的试探周期）。
func (b *brutalBudget[U]) leave(user U, m *brutalMember, capBPS uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	set := b.users[user]
	if set == nil {
		return
	}
	delete(set, m)
	if len(set) == 0 {
		delete(b.users, user)
		return
	}
	share := budgetShare(capBPS, len(set))
	for member := range set {
		member.apply(share)
	}
}

// budgetShare 是每用户总预算按连接数平分的结果，不低于 minBrutalShareBPS。
func budgetShare(capBPS uint64, n int) uint64 {
	if n < 1 {
		n = 1
	}
	share := capBPS / uint64(n)
	if share < minBrutalShareBPS {
		return minBrutalShareBPS
	}
	return share
}

// brutalAllot 是这条连接实际能用的速率：份额再大也不超过它自己的 base。
func brutalAllot(base, share uint64) uint64 {
	if share < base {
		return share
	}
	return base
}

// apply 把新的份额落到这条连接上：有自适应控制器就交给它（它只降不升），
// 否则直接重建 BrutalSender。
func (m *brutalMember) apply(share uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := brutalAllot(m.base, share)
	m.allot = want
	if m.ctrl != nil {
		m.ctrl.setDeclared(want)
		return
	}
	m.conn.SetCongestionControl(hyCC.NewBrutalSender(want, m.debug, m.logger))
}

// attach 在控制器建好之后挂上，并把当前份额作为它的上限。
func (m *brutalMember) attach(ctrl *brutalController) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ctrl = ctrl
	if m.allot > 0 {
		ctrl.setDeclared(m.allot)
	}
}
