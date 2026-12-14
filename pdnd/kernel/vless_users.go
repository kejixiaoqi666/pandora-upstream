package kernel

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/aegispanel/nodeagent/core"
)

func (a *vlessAdapter) lookupUser(id string) (core.User, bool) {
	a.mu.RLock()
	user, ok := a.users[id]
	a.mu.RUnlock()
	return user, ok
}

func (a *vlessAdapter) AddUsers(users []core.User) error {
	validated := make([]core.User, 0, len(users))
	for _, user := range users {
		parsed, err := uuid.Parse(user.UUID)
		if err != nil {
			return fmt.Errorf("vless 用户 %q uuid 无效", user.UUID)
		}
		user.UUID = parsed.String()
		validated = append(validated, user)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return fmt.Errorf("vless 适配器已关闭")
	}
	for _, user := range validated {
		if _, exists := a.users[user.UUID]; !exists {
			a.users[user.UUID] = user
		}
	}
	return nil
}

func (a *vlessAdapter) UpsertUsers(users []core.User) error {
	validated := make([]core.User, 0, len(users))
	for _, user := range users {
		parsed, err := uuid.Parse(user.UUID)
		if err != nil {
			return fmt.Errorf("vless 用户 %q uuid 无效", user.UUID)
		}
		user.UUID = parsed.String()
		validated = append(validated, user)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return fmt.Errorf("vless 适配器已关闭")
	}
	for _, user := range validated {
		if previous, exists := a.users[user.UUID]; exists {
			a.limiters.Remove(previous.ID)
		}
		a.users[user.UUID] = user
	}
	return nil
}

func (a *vlessAdapter) DelUsers(ids []string) error {
	a.mu.Lock()
	var removed []int64
	for _, id := range ids {
		if parsed, err := uuid.Parse(id); err == nil {
			key := parsed.String()
			// 顺手丢掉这个用户的令牌桶，否则用户删了桶还留着。
			if user, ok := a.users[key]; ok {
				a.limiters.Remove(user.ID)
				removed = append(removed, user.ID)
			}
			delete(a.users, key)
		}
	}
	a.mu.Unlock()
	// 先删表、再踢线（锁外关连接）：已有的长连接、mux 会话随之断开。
	a.sessions.revoke(removed)
	return nil
}

func (a *vlessAdapter) SnapshotTraffic() ([]core.UserTraffic, error) {
	return a.sessions.snapshot(), nil
}

func (a *vlessAdapter) deviceTracker() *onlineDevices { return &a.online }

func (a *vlessAdapter) OnlineIPs() map[int64][]string { return a.online.snapshot() }

func (a *vlessAdapter) addTraffic(user core.User, upload, download int64) {
	a.sessions.add(user, upload, download)
}
