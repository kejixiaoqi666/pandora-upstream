package repo

import (
	"context"
	"errors"
	"time"

	"github.com/aegispanel/aegis/internal/module/auth/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// LockAdminRow 在当前事务里锁住这个人的管理员名单行（FOR UPDATE）；不在名单里返回 false。
// 建令牌时先锁它，再数这个人还在用的令牌：同一个人并发建令牌排队，取消管理员（删这一行）也要等。
func (r *Repo) LockAdminRow(ctx context.Context, userID uuid.UUID) (bool, error) {
	var ids []uuid.UUID
	err := r.d.Conn(ctx).Raw("SELECT user_id FROM admins WHERE user_id = ? FOR UPDATE", userID).Scan(&ids).Error
	return len(ids) > 0, err
}

// CountLiveAPITokens 数这个人没吊销、没到期的令牌。
func (r *Repo) CountLiveAPITokens(ctx context.Context, userID uuid.UUID, now time.Time) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Model(&model.APIToken{}).
		Where("user_id = ? AND revoked_at IS NULL AND expires_at > ?", userID, now).Count(&n).Error
	return n, err
}

// PurgeDeadAPITokens 删掉这个人在 before 以前就已吊销或到期的令牌行（列表里不再显示，审计里有建与吊销的记录）。
func (r *Repo) PurgeDeadAPITokens(ctx context.Context, userID uuid.UUID, before time.Time) error {
	return r.d.Conn(ctx).
		Where("user_id = ? AND (revoked_at < ? OR expires_at < ?)", userID, before, before).
		Delete(&model.APIToken{}).Error
}

// InsertAPIToken 写一行令牌，回填 id。
func (r *Repo) InsertAPIToken(ctx context.Context, t *model.APIToken) error {
	return r.d.Conn(ctx).Create(t).Error
}

// APITokens 返回全部令牌（新的在前）；每个管理员最多十来个在用的，不分页。
func (r *Repo) APITokens(ctx context.Context) ([]model.APIToken, error) {
	var rows []model.APIToken
	err := r.d.Conn(ctx).Order("created_at DESC, id DESC").Find(&rows).Error
	return rows, err
}

// APITokenByHash 按明文的 SHA-256 找令牌；没有返回 found=false。
func (r *Repo) APITokenByHash(ctx context.Context, hash []byte) (model.APIToken, bool, error) {
	var t model.APIToken
	err := r.d.Conn(ctx).Where("token_hash = ?", hash).Take(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.APIToken{}, false, nil
	}
	return t, err == nil, err
}

// RevokeAPIToken 吊销一个还没吊销的令牌，回被吊销的那一行；不存在或早已吊销返回 found=false。
func (r *Repo) RevokeAPIToken(ctx context.Context, id uuid.UUID, now time.Time) (model.APIToken, bool, error) {
	var rows []model.APIToken
	err := r.d.Conn(ctx).Raw(`UPDATE admin_api_tokens SET revoked_at = ?
		WHERE id = ? AND revoked_at IS NULL RETURNING *`, now, id).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return model.APIToken{}, false, err
	}
	return rows[0], true, nil
}

// RevokeUserAPITokens 先锁管理员行（与 LockAdminRow 同一把，签发在同一把锁下核会话纪元），再吊销这个人全部在用的令牌。
func (r *Repo) RevokeUserAPITokens(ctx context.Context, userID uuid.UUID, now time.Time) error {
	if _, err := r.LockAdminRow(ctx, userID); err != nil {
		return err
	}
	return r.d.Conn(ctx).Exec(`UPDATE admin_api_tokens SET revoked_at = ?
		WHERE user_id = ? AND revoked_at IS NULL`, now, userID).Error
}

// TouchAPIToken 记最近使用时间：上次记的早于 since 才写（读路径上不每次都写）。
func (r *Repo) TouchAPIToken(ctx context.Context, id uuid.UUID, now, since time.Time) error {
	return r.d.Conn(ctx).Exec(`UPDATE admin_api_tokens SET last_used_at = ?
		WHERE id = ? AND (last_used_at IS NULL OR last_used_at < ?)`, now, id, since).Error
}
