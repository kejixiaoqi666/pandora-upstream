package kernel

import (
	"errors"
	"sync"
	"sync/atomic"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/kernel/base"
)

// 单用户连接数上限（升级计划批 2a）：数的是用户同时打开的上游连接——每条 TCP 连接、
// 每个 UDP 会话各算一条，所有协议同一口径（mux / QUIC 里的每个请求也各算一条）。
// 名额在 routedDataPlane 拨号前占、上游关掉时还（经出站租约的关闭钩子，不包连接，
// splice 与 UDP 批量收发照旧）。同一面板的各入站共用一份（与按用户限速同一作用域），
// 用户同时连同机的几个节点也只有一份名额。上限来自名单 core.User.ConnLimit，0 = 不限。

// errConnLimit：用户同时打开的上游连接已达上限，新连接被拒。
var errConnLimit = base.MarkConnError(base.ConnErrLimit, errors.New("已达连接数上限"))

// connQuota 是一个面板作用域内按用户的上游连接名额。零值可用。
type connQuota struct {
	// limited 是有上限的用户数：为 0 时 acquire 不加锁直接放行，没配上限的节点零开销。
	limited atomic.Int32
	mu      sync.Mutex
	limits  map[int64]int
	open    map[int64]int
}

// setUsers 按名单更新这些用户的上限；没出现在 users 里的用户不动。
// 被移出名单的用户留着旧上限也无害：认证不过，用不到名额。
func (q *connQuota) setUsers(users []core.User) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, u := range users {
		if u.ID <= 0 {
			continue
		}
		if u.ConnLimit > 0 {
			if q.limits == nil {
				q.limits = make(map[int64]int)
			}
			q.limits[u.ID] = u.ConnLimit
		} else {
			delete(q.limits, u.ID)
		}
	}
	q.limited.Store(int32(len(q.limits))) //nolint:gosec // 用户数远小于 int32 上限
}

// acquire 给用户占一个名额。ok=false 表示已满；release 为 nil 表示这个用户不限、无须归还。
// release 可重复调用，只还一次。
func (q *connQuota) acquire(uid int64) (release func(), ok bool) {
	if q == nil || uid <= 0 || q.limited.Load() == 0 {
		return nil, true
	}
	q.mu.Lock()
	limit := q.limits[uid]
	if limit <= 0 {
		q.mu.Unlock()
		return nil, true
	}
	if q.open[uid] >= limit {
		q.mu.Unlock()
		return nil, false
	}
	if q.open == nil {
		q.open = make(map[int64]int)
	}
	q.open[uid]++
	q.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			if n := q.open[uid] - 1; n > 0 {
				q.open[uid] = n
			} else {
				delete(q.open, uid)
			}
			q.mu.Unlock()
		})
	}, true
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
