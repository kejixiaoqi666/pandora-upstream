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
//	tfa:{sha256}  string 这张凭证已试的次数，TTL 同上
func secondFactorKey(hash string) string      { return "tf:" + hash }
func secondFactorTriesKey(hash string) string { return "tfa:" + hash }

// putSecondFactor 登记一张待验证凭证（hash 是明文的 SHA-256 hex）。
func (st *sessionStore) putSecondFactor(ctx context.Context, hash string, c secondFactorChallenge, ttl time.Duration) error {
	v := strings.Join([]string{c.UserID.String(), c.Audience, c.Epoch, c.AMR}, "|")
	return st.rdb.Set(ctx, secondFactorKey(hash), v, ttl).Err()
}

// 读凭证并把试的次数加一：没有回 {0}；回 {1, 值, 次数}。次数键与凭证同寿。
var secondFactorTryScript = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if not v then return {0} end
local n = redis.call('INCR', KEYS[2])
if n == 1 then
  local ttl = redis.call('PTTL', KEYS[1])
  if ttl > 0 then redis.call('PEXPIRE', KEYS[2], ttl) end
end
return {1, v, n}
`)

// trySecondFactor 读一张凭证并记一次尝试；凭证不存在或格式不对 ok 为 false。
func (st *sessionStore) trySecondFactor(ctx context.Context, hash string) (secondFactorChallenge, int64, bool, error) {
	res, err := secondFactorTryScript.Run(ctx, st.rdb, []string{secondFactorKey(hash), secondFactorTriesKey(hash)}).Slice()
	if err != nil {
		return secondFactorChallenge{}, 0, false, err
	}
	if len(res) < 3 || toInt64(res[0]) != 1 {
		return secondFactorChallenge{}, 0, false, nil
	}
	parts := strings.Split(toString(res[1]), "|")
	if len(parts) != 4 {
		return secondFactorChallenge{}, 0, false, nil
	}
	uid, err := uuid.Parse(parts[0])
	if err != nil {
		return secondFactorChallenge{}, 0, false, nil
	}
	return secondFactorChallenge{UserID: uid, Audience: parts[1], Epoch: parts[2], AMR: parts[3]}, toInt64(res[2]), true, nil
}

// consumeSecondFactor 用掉（删掉）一张凭证；本来就没有回 false。
func (st *sessionStore) consumeSecondFactor(ctx context.Context, hash string) (bool, error) {
	// 只看凭证键删没删到（次数键寿命略长于凭证时也不能算「用掉了一张」）
	n, err := st.rdb.Del(ctx, secondFactorKey(hash)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return false, err
	}
	if err := st.rdb.Del(ctx, secondFactorTriesKey(hash)).Err(); err != nil && !errors.Is(err, redis.Nil) {
		return false, err
	}
	return n > 0, nil
}
