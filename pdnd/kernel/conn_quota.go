package kernel

import (
	"errors"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel/base"
)

// 按用户的连接数上限：数的是一个用户同时打开的上游连接，每条 TCP 连接、每个 UDP 会话各算一条，
// 所有协议同一口径（mux / QUIC 里的每个请求也各算一条）。名额在 routedDataPlane 拨号前占（要嗅探的在嗅探之前占，
// 嗅探中关掉的由嗅探包装归还），上游关掉时还：归还挂在出站租约的关闭钩子上（outbound.WithCloseHook），不再包一层连接，
// splice 与 UDP 批量收发照旧。同一面板的各入站共用一份（与按用户限速同一作用域，tagScope），
// 用户同时连同机的几个入站也只有一份名额。上限来自名单 core.User.ConnLimit，0 = 不限；
// 超限拒绝新连接，已开着的不踢（上限调低、或由不限改成有限后，要等开着的降到上限以下才放行）。

// errConnLimit：用户同时打开的上游连接已达上限，新连接被拒。分类是 limit：不是敌意行为，防御层不计。
var errConnLimit = base.MarkConnError(base.ConnErrLimit, errors.New("已达连接数上限"))

// connQuota 是一个面板作用域内按用户的上游连接名额。零值可用。
//
// 每个用户不论有没有上限都一直计数：上限由「不限」改成有限时，开着的连接也算在里面，
// 不会在旧连接之外再放行一整份（规则卡「开着的降到上限以下才放行」）。计数与上限都是挂在用户条目上的原子量，
// 不加全局锁；上限只决定放不放行。条目只给配了上限或真连过的用户建，建了不删（每个约百字节，1 万个用户约 1 MB，
// 节点端重启或升级时清空）：计数归零时删条目，会与同时到来的 acquire 竞争，丢掉开着的连接的计数（协调线程 12-01 定）。
type connQuota struct {
	users sync.Map // int64 → *userConnQuota
}

type userConnQuota struct {
	mu     sync.RWMutex
	shared *quotaSlot
	open   atomic.Int32
	limit  atomic.Int32 // 0 = 不限
}

type quotaSlot struct{ open, limit atomic.Int32 }

func (e *userConnQuota) setLimit(n int32) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	e.limit.Store(n)
	if e.shared != nil {
		e.shared.limit.Store(n)
	}
}

// entry 取用户的条目，没有就建。
func (q *connQuota) entry(uid int64) *userConnQuota {
	if v, ok := q.users.Load(uid); ok {
		return v.(*userConnQuota)
	}
	v, _ := q.users.LoadOrStore(uid, &userConnQuota{})
	return v.(*userConnQuota)
}

// setUsers 按名单更新这些用户的上限；不在 users 里的用户不动。不限的用户还没有条目时不建（连上来时 acquire 再建），
// 条目只给配了上限或真连过的用户。被移出名单的用户留着旧上限也无害：认证不过，用不到名额；再加回来时按新名单改。
func (q *connQuota) setUsers(users []core.User) {
	for _, u := range users {
		if u.ID <= 0 {
			continue
		}
		limit := int32(min(max(u.ConnLimit, 0), math.MaxInt32)) //nolint:gosec // 已夹到 int32 范围
		if limit == 0 {
			if v, ok := q.users.Load(u.ID); ok {
				v.(*userConnQuota).setLimit(0)
			}
			continue
		}
		q.entry(u.ID).setLimit(limit)
	}
}

// acquire 给用户占一个名额。ok=false 表示已达上限；匿名（uid <= 0）不计、release 为 nil。
// release 可重复调用，只还一次。
func (q *connQuota) acquire(uid int64) (release func(), ok bool) {
	if q == nil || uid <= 0 {
		return nil, true
	}
	e := q.entry(uid)
	e.mu.RLock()
	defer e.mu.RUnlock()
	count, cap := &e.open, &e.limit
	if e.shared != nil {
		count, cap = &e.shared.open, &e.shared.limit
	}
	for {
		n, limit := count.Load(), cap.Load()
		if limit > 0 && n >= limit {
			return nil, false
		}
		if count.CompareAndSwap(n, n+1) {
			if e.shared != nil {
				e.open.Add(1)
			}
			break
		}
	}
	var done atomic.Bool
	return func() {
		if done.CompareAndSwap(false, true) {
			e.release(uid)
		}
	}, true
}

// release 还一个名额。计数已是 0 还要还，说明某条路径还了两次（或没占就还）：不减成负数（负数会多放行），
// 记一条 Debug，免得重复归还被悄悄掩盖。
func (e *userConnQuota) release(uid int64) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for {
		n := e.open.Load()
		if n <= 0 {
			slog.Debug("连接数名额归还时计数已为 0，忽略这次归还", "uid", uid)
			return
		}
		if e.open.CompareAndSwap(n, n-1) {
			if e.shared != nil {
				e.shared.open.Add(-1)
			}
			return
		}
	}
}

// connQuotaFor 取入站 tag 所在面板作用域的共用名额表（tagScope 见 limiter_scope.go）。
func (c *NativeCore) connQuotaFor(tag string) *connQuota {
	scope := tagScope(tag)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.quotas == nil {
		c.quotas = make(map[string]*connQuota)
	}
	q := c.quotas[scope]
	if q == nil {
		q = &connQuota{}
		c.quotas[scope] = q
	}
	return q
}
