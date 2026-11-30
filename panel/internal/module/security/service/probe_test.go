package service

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/aegispanel/aegis/internal/module/security/repo"
)

// 没匹配路由的请求不要登录就能发：每条随便写的路径都会在 Redis 里建一个来源计数键。
// 键从建出来起就带期限；当天超过行数上限、不落库的路径，键在同一趟里删掉。
func TestProbeSourceKeysExpireAndOverflowIsDropped(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	s := New(nil, nil, nil)
	s.UseRedis(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	now := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	s.NoteProbe(ctx, "203.0.113.7", "curl/8", "/.env")
	s.NoteProbe(ctx, "203.0.113.8", "curl/8", "/.env")
	s.NoteProbe(ctx, "203.0.113.7", "curl/8", "/overflow.php")

	day := now.In(beijing)
	kept := probeRedisKey(day.Format("20060102"), "/.env", "curl")
	dropped := probeRedisKey(day.Format("20060102"), "/overflow.php", "curl")
	for _, k := range []string{kept, dropped} {
		if !mr.Exists(k) {
			t.Fatalf("键 %s 没建出来", k)
		}
		if ttl := mr.TTL(k); ttl <= 0 || ttl > probeKeyTTL {
			t.Fatalf("键 %s 的期限是 %v，应在 (0, %v] 内：没有期限的键会一直留在 Redis 里", k, ttl, probeKeyTTL)
		}
	}

	rows := []repo.ProbeRow{{Path: "/.env", UAClass: "curl"}}
	s.probeSources(ctx, day, rows, []string{dropped})
	if rows[0].Sources != 2 {
		t.Fatalf("不同来源数 = %d，要 2", rows[0].Sources)
	}
	if mr.Exists(dropped) {
		t.Fatal("不落库的路径，键该当场删掉")
	}
	if !mr.Exists(kept) {
		t.Fatal("落库的路径，键要留到当天结束后自己过期（后面的批次还要接着数）")
	}
}
