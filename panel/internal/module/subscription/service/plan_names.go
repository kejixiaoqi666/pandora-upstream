package service

// 拉取路径取套餐名（配置名「站点名 · 套餐名」要用）。套餐名极少变，进程内按套餐 id 缓存 30 秒，
// 不让每次拉取多两条 catalog 查询；读失败不让拉取失败，调用方回落成只有站点名。

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
)

const planNameTTL = 30 * time.Second

type planNameEntry struct {
	name string
	at   time.Time
}

// planNameCache 是套餐名的进程内缓存。零值可用。
type planNameCache struct {
	mu sync.Mutex
	m  map[uuid.UUID]planNameEntry
}

// get 返回套餐名；读不到（套餐不在、catalog 出错）返回空串，失败不缓存。
func (c *planNameCache) get(ctx context.Context, src Catalog, id uuid.UUID, now time.Time) string {
	c.mu.Lock()
	if e, ok := c.m[id]; ok && now.Sub(e.at) < planNameTTL {
		c.mu.Unlock()
		return e.name
	}
	c.mu.Unlock()
	plans, err := src.PlansByIDs(ctx, []uuid.UUID{id})
	if err != nil {
		return ""
	}
	p, ok := plans[id]
	if !ok {
		return ""
	}
	c.mu.Lock()
	if c.m == nil {
		c.m = make(map[uuid.UUID]planNameEntry)
	}
	if len(c.m) > 1024 {
		clear(c.m)
	}
	c.m[id] = planNameEntry{name: p.Name, at: now}
	c.mu.Unlock()
	return p.Name
}
