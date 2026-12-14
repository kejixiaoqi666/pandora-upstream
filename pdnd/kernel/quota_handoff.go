package kernel

import (
	"errors"
	"github.com/aegispanel/nodeagent/core"
	"slices"
	"sync/atomic"
	"unsafe"
)

type speedGroup struct {
	scope string
	pool  *core.SpeedLimiters
	cap   int
}

// 主循环暂停期间布局不变。保留原面板用户行，后接按完整标签排序的节点用户行。
func (c *NativeCore) speedGroups(users map[string][]int64) []speedGroup {
	c.mu.RLock()
	defer c.mu.RUnlock()
	scopes := make([]string, 0, len(users))
	for scope := range users {
		scopes = append(scopes, scope)
	}
	slices.Sort(scopes)
	var groups []speedGroup
	for _, scope := range scopes {
		groups = append(groups, speedGroup{scope, c.limiters[scope], 0})
	}
	var tags []string
	for tag, in := range c.inbounds {
		if nodeSpeedCapKbps(&in.spec.Config) > 0 {
			tags = append(tags, tag)
		}
	}
	slices.Sort(tags)
	for _, tag := range tags {
		groups = append(groups, speedGroup{tagScope(tag), c.limiters[nodePoolKey(tag)], nodeSpeedCapKbps(&c.inbounds[tag].spec.Config)})
	}
	return groups
}

func (c *NativeCore) SpeedTableSize(users map[string][]int64) int {
	size := 0
	for _, g := range c.speedGroups(users) {
		size += 8 * len(users[g.scope])
	}
	return size
}

func (c *NativeCore) BindSpeeds(users map[string][]int64, speeds map[string]map[int64]int, data []byte, owner bool) (func(), error) {
	if len(data) != c.SpeedTableSize(users) {
		return nil, errors.New("限速表长度不匹配")
	}
	for _, ids := range users {
		slices.Sort(ids)
	}
	var undo []func()
	detach := func() {
		for _, f := range undo {
			f()
		}
	}
	for _, g := range c.speedGroups(users) {
		scope, pool := g.scope, g.pool
		for _, id := range users[scope] {
			slot := (*atomic.Int64)(unsafe.Pointer(&data[0]))
			data = data[8:]
			kbps := speeds[scope][id]
			if g.cap == 0 && kbps <= 0 || g.cap > 0 && kbps > 0 && kbps <= g.cap {
				continue
			}
			if pool == nil {
				detach()
				return nil, errors.New("入站未接入共享限速器")
			}
			l := pool.For(core.User{ID: id, SpeedLimit: kbps})
			undo = append(undo, core.BindSpeed(l, slot, owner))
		}
	}
	return detach, nil
}

// 两代各自保留本地占用量，交接期间共用原子总数。旧进程退出后只看本地，
// 所以旧进程崩溃也不会把名额永久占住。按面板、用户固定排序，不在共享区放 Go 指针。
func (c *NativeCore) BindQuotas(users map[string][]int64, data []byte, owner bool) (func(), error) {
	scopes := make([]string, 0, len(users))
	count := 0
	for scope, ids := range users {
		scopes = append(scopes, scope)
		count += len(ids)
	}
	slices.Sort(scopes)
	if len(data) != count*int(unsafe.Sizeof(quotaSlot{})) {
		return nil, errors.New("连接名额表长度不匹配")
	}
	entries := make([]*userConnQuota, 0, count)
	detach := func() {
		for _, e := range entries {
			e.mu.Lock()
			e.shared = nil
			e.mu.Unlock()
		}
	}
	slots := unsafe.Slice((*quotaSlot)(unsafe.Pointer(unsafe.SliceData(data))), count)
	for _, scope := range scopes {
		q := c.connQuotaFor(scope)
		ids := users[scope]
		slices.Sort(ids)
		for _, id := range ids {
			e := q.entry(id)
			slot := &slots[len(entries)]
			e.mu.Lock()
			if owner {
				slot.open.Store(e.open.Load())
				slot.limit.Store(e.limit.Load())
			} else if e.open.Load() != 0 || slot.limit.Load() != e.limit.Load() {
				e.mu.Unlock()
				detach()
				return nil, errors.New("连接上限不匹配")
			}
			e.shared = slot
			e.mu.Unlock()
			entries = append(entries, e)
		}
	}
	return detach, nil
}
