package kernel

import (
	"errors"
	"github.com/aegispanel/nodeagent/core"
	"slices"
	"sync/atomic"
	"unsafe"
)

func (c *NativeCore) BindSpeeds(users map[string][]int64, speeds map[string]map[int64]int, data []byte, owner bool) (func(), error) {
	scopes := make([]string, 0, len(users))
	for scope := range users {
		scopes = append(scopes, scope)
	}
	slices.Sort(scopes)
	var undo []func()
	detach := func() {
		for _, f := range undo {
			f()
		}
	}
	for _, scope := range scopes {
		c.mu.RLock()
		pool := c.limiters[scope]
		c.mu.RUnlock()
		for _, id := range users[scope] {
			slot := (*atomic.Int64)(unsafe.Pointer(&data[0]))
			data = data[8:]
			kbps := speeds[scope][id]
			if kbps <= 0 {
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
