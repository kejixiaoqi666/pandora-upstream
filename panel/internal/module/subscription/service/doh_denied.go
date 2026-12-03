package service

import (
	"crypto/sha256"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"
)

// 私有 DoH 的拒绝缓存（2026-11-14 用户「12 一起做了」）：线上每小时几千次 DoH 404，九成以上来自一枚
// 11-08 就停用的共用令牌，每次都要查一遍库。令牌「不存在」或「已吊销且过了宽限期」是回不来的拒绝，
// 记下来 dohDeniedTTL 内同一令牌直接回伪装 404，不查库、不写日志。
//
// 只缓存这两种：账号停用、订阅过期或停用都可能被恢复，照常每次现查。只用在 DoH：订阅拉取的「旧链接仍被拉取」
// 归因要每次走认证（recordRevoked 自己按凭据与来源采样）。代价是缓存期内 DoH 上这枚令牌的旧链接采样会少记
// （每枚令牌每 dohDeniedTTL 至多走一次认证），以及迁入旧站令牌（import-xboard）恰好在缓存期内被导入时晚几分钟才认。
const (
	dohDeniedTTL  = 5 * time.Minute
	dohDeniedSize = 20000
)

// dohDenied 是按令牌哈希的有界 TTL 集合，并发安全。键是 sha256(令牌)，不在内存里留令牌原文。
// expirable.NewLRU 会起一个清理 goroutine、库没有关掉它的方法，所以第一次用到时才建（同 node 的 deliveryCache）。
type dohDenied struct {
	mu  sync.Mutex
	lru atomic.Pointer[expirable.LRU[[sha256.Size]byte, struct{}]]
}

func (c *dohDenied) store() *expirable.LRU[[sha256.Size]byte, struct{}] {
	if l := c.lru.Load(); l != nil {
		return l
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if l := c.lru.Load(); l != nil {
		return l
	}
	l := expirable.NewLRU[[sha256.Size]byte, struct{}](dohDeniedSize, nil, dohDeniedTTL)
	c.lru.Store(l)
	return l
}

func (c *dohDenied) has(token string) bool {
	_, ok := c.store().Get(sha256.Sum256([]byte(token)))
	return ok
}

func (c *dohDenied) add(token string) {
	c.store().Add(sha256.Sum256([]byte(token)), struct{}{})
}
