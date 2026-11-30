package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Redis 里的两步验证待验证凭证：
//
//	tf:{sha256}   string <uid>|<audience>|<epoch>|<amr>，TTL 5 分钟
//	tfa:{sha256}  string 这张凭证已试的次数（ratelimit.Counter），TTL 从第一次尝试起 5 分钟
func secondFactorKey(hash string) string      { return "tf:" + hash }
func secondFactorTriesKey(hash string) string { return "tfa:" + hash }

// putSecondFactor 登记一张待验证凭证（hash 是明文的 SHA-256 hex）。
func (st *sessionStore) putSecondFactor(ctx context.Context, hash string, c secondFactorChallenge, ttl time.Duration) error {
	v := strings.Join([]string{c.UserID.String(), c.Audience, c.Epoch, c.AMR}, "|")
	return st.rdb.Set(ctx, secondFactorKey(hash), v, ttl).Err()
}

// trySecondFactor 读一张凭证并记一次尝试（次数用 ratelimit.Counter 原子计，并发请求各占一次）；
// 凭证不存在或格式不对 ok 为 false，不记次数。次数键从第一次尝试起活 ttl，比凭证略长也无妨：凭证没了就到不了这里。
func (st *sessionStore) trySecondFactor(ctx context.Context, hash string, ttl time.Duration) (secondFactorChallenge, int, bool, error) {
	v, err := st.rdb.Get(ctx, secondFactorKey(hash)).Result()
	if errors.Is(err, redis.Nil) {
		return secondFactorChallenge{}, 0, false, nil
	}
	if err != nil {
		return secondFactorChallenge{}, 0, false, err
	}
	parts := strings.Split(v, "|")
	if len(parts) != 4 {
		return secondFactorChallenge{}, 0, false, nil
	}
	uid, err := uuid.Parse(parts[0])
	if err != nil {
		return secondFactorChallenge{}, 0, false, nil
	}
	n, _, err := st.attempts.Incr(ctx, secondFactorTriesKey(hash), ttl, 0, 0)
	if err != nil {
		return secondFactorChallenge{}, 0, false, err
	}
	return secondFactorChallenge{UserID: uid, Audience: parts[1], Epoch: parts[2], AMR: parts[3]}, n, true, nil
}

// consumeSecondFactor 用掉（删掉）一张凭证；本来就没有回 false。
// 次数键不删，留它按 TTL 自然过期：并发时别的请求可能已读过凭证、还没计数，删了次数键它们会在新键上从 1 重数，
// 越过 5 次上限走到校验（审查跑出过 30 个并发错码有 10 次到了校验）。
func (st *sessionStore) consumeSecondFactor(ctx context.Context, hash string) (bool, error) {
	n, err := st.rdb.Del(ctx, secondFactorKey(hash)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return false, err
	}
	return n > 0, nil
}
