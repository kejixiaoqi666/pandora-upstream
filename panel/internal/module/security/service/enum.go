package service

import (
	"context"
	"sync"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 猜链接检测：同一来源 IP 在 10 分钟内试了 N 个不同的、不存在的订阅令牌，就判命中（原因 token_enum）。
// 正常用户手里只有自己的链接；一个来源接连试很多个不存在的令牌，几乎一定是在枚举。
// 计数放在进程内（部署是单实例），按 IP 记不同令牌的短哈希，每个 IP 最多记 enumSetCap 个，整张表有上限；
// 订阅拉取失败（令牌不存在、已停用）时由订阅入口调 NoteDenied 记一笔，Check 里只读这张表，不碰库和 Redis。

const (
	enumWindow = 10 * time.Minute
	// 每个来源最多记这么多个令牌（上限比设置的最大值 200 略大，超了也只是「早已命中」）
	enumSetCap = 256
	// 表里最多这么多个来源；满了先清掉已过期的，还满就整体清空
	enumMaxIPs = 20000
)

type enumEntry struct {
	start  time.Time
	tokens map[string]struct{}
}

type enumTracker struct {
	mu sync.Mutex
	m  map[string]*enumEntry
}

func newEnumTracker() *enumTracker { return &enumTracker{m: map[string]*enumEntry{}} }

// note 记一笔：ip 试了 token（短哈希）；返回这个来源在窗口内试过的不同令牌数。
func (t *enumTracker) note(ip, short string, now time.Time) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.m[ip]
	if e == nil || now.Sub(e.start) > enumWindow {
		if e == nil && len(t.m) >= enumMaxIPs {
			t.sweep(now)
		}
		e = &enumEntry{start: now, tokens: map[string]struct{}{}}
		t.m[ip] = e
	}
	if len(e.tokens) < enumSetCap {
		e.tokens[short] = struct{}{}
	}
	return len(e.tokens)
}

// count 读 ip 在窗口内试过的不同令牌数。
func (t *enumTracker) count(ip string, now time.Time) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.m[ip]
	if e == nil || now.Sub(e.start) > enumWindow {
		return 0
	}
	return len(e.tokens)
}

func (t *enumTracker) sweep(now time.Time) {
	for ip, e := range t.m {
		if now.Sub(e.start) > enumWindow {
			delete(t.m, ip)
		}
	}
	if len(t.m) >= enumMaxIPs {
		t.m = map[string]*enumEntry{}
	}
}

// NoteDenied 记一次「令牌不存在 / 已失效」的订阅拉取，供猜链接检测与自动临时封禁用；两样都没启用时什么都不做。
func (s *Service) NoteDenied(ctx context.Context, ip, token string) {
	snap := s.snap.Load()
	if ip == "" || token == "" || reqmeta.From(ctx).Ops {
		return
	}
	if snap.enumLimit > 0 {
		s.enum.note(sourceNet(ip), TokenHash(token)[:16], s.clock())
	}
	s.noteBad(snap, ip, "")
}
