package repo

import (
	"context"

	"github.com/google/uuid"
)

// CredentialRef 是一份凭据的归属（含已吊销的）：水印溯源要拿所有凭据的标记比对。
type CredentialRef struct {
	ID             uuid.UUID `gorm:"column:id"`
	UserID         uuid.UUID `gorm:"column:user_id"`
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	Status         string    `gorm:"column:status"`
}

// CredentialRefs 列出全部凭据的归属，一条 SQL。只给后台溯源用，凭据表按订阅数量级增长，不进热路径。
func (r *Repo) CredentialRefs(ctx context.Context) ([]CredentialRef, error) {
	var out []CredentialRef
	err := r.d.Conn(ctx).Raw(`SELECT id, user_id, subscription_id, status FROM subscription_credentials`).Scan(&out).Error
	return out, mapErr(err)
}
