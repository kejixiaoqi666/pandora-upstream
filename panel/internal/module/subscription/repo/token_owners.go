package repo

import (
	"context"

	"github.com/google/uuid"
)

// TokenOwners 按令牌哈希批量找订阅主人（含已吊销的凭据：旧链接被拦也要认得出是谁的），一条 SQL，
// 走 subscription_credentials 的 token_hash 唯一索引。返回 map[哈希字节串]用户 id。
func (r *Repo) TokenOwners(ctx context.Context, hashes [][]byte) (map[string]uuid.UUID, error) {
	out := map[string]uuid.UUID{}
	if len(hashes) == 0 {
		return out, nil
	}
	var rows []struct {
		TokenHash []byte    `gorm:"column:token_hash"`
		UserID    uuid.UUID `gorm:"column:user_id"`
	}
	err := r.d.Conn(ctx).Raw(`
		SELECT sc.token_hash, s.user_id
		  FROM subscription_credentials sc
		  JOIN subscriptions s ON s.id = sc.subscription_id
		 WHERE sc.token_hash IN ?`, hashes).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	for _, row := range rows {
		out[string(row.TokenHash)] = row.UserID
	}
	return out, nil
}

// TokenHashesByUsers 取这些用户名下全部凭据（含已吊销）的令牌哈希，最多 limit 个，一条 SQL。
func (r *Repo) TokenHashesByUsers(ctx context.Context, userIDs []uuid.UUID, limit int) ([][]byte, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	var out [][]byte
	err := r.d.Conn(ctx).Raw(`
		SELECT sc.token_hash
		  FROM subscriptions s
		  JOIN subscription_credentials sc ON sc.subscription_id = s.id
		 WHERE s.user_id IN ?
		 LIMIT ?`, userIDs, limit).Scan(&out).Error
	return out, mapErr(err)
}
