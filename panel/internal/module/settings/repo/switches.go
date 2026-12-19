package repo

import (
	"context"

	"github.com/aegispanel/aegis/internal/module/settings/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ListSwitches 按 code 升序返回全部开关。
func (r *Repo) ListSwitches(ctx context.Context) ([]model.FeatureSwitch, error) {
	var out []model.FeatureSwitch
	if err := r.d.Conn(ctx).Order("code").Find(&out).Error; err != nil {
		return nil, err
	}
	if out == nil {
		return []model.FeatureSwitch{}, nil
	}
	return out, nil
}

// GetSwitch 读一个开关；缺行 ok 为 false。
func (r *Repo) GetSwitch(ctx context.Context, code string) (model.FeatureSwitch, bool, error) {
	return r.getSwitch(ctx, code, false)
}

// LockSwitch 同 GetSwitch，并加 FOR UPDATE。
func (r *Repo) LockSwitch(ctx context.Context, code string) (model.FeatureSwitch, bool, error) {
	return r.getSwitch(ctx, code, true)
}

func (r *Repo) getSwitch(ctx context.Context, code string, lock bool) (model.FeatureSwitch, bool, error) {
	q := r.d.Conn(ctx).Where("code = ?", code).Limit(1)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var rows []model.FeatureSwitch
	if err := q.Find(&rows).Error; err != nil {
		return model.FeatureSwitch{}, false, err
	}
	if len(rows) == 0 {
		return model.FeatureSwitch{}, false, nil
	}
	return rows[0], true, nil
}

// UpdateSwitch 改 enabled、reason、changed_by。
func (r *Repo) UpdateSwitch(ctx context.Context, code string, enabled bool, reason *string, by *uuid.UUID) error {
	return r.d.Conn(ctx).Model(&model.FeatureSwitch{}).Where("code = ?", code).Updates(map[string]any{
		"enabled":    enabled,
		"reason":     reason,
		"changed_by": by,
		"updated_at": gorm.Expr("now()"),
	}).Error
}

// ListSwitchAccounts 返回全部开关的账号名单，按 (switch_code, created_at, user_id) 升序。
func (r *Repo) ListSwitchAccounts(ctx context.Context) ([]model.FeatureSwitchAccount, error) {
	var out []model.FeatureSwitchAccount
	if err := r.d.Conn(ctx).Order("switch_code, created_at, user_id").Find(&out).Error; err != nil {
		return nil, err
	}
	return out, nil
}

// SwitchAccountIDs 返回一个开关名单里的账号。
func (r *Repo) SwitchAccountIDs(ctx context.Context, code string) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.d.Conn(ctx).Model(&model.FeatureSwitchAccount{}).Where("switch_code = ?", code).Pluck("user_id", &out).Error
	return out, err
}

// CountSwitchAccounts 数一个开关名单里的账号。
func (r *Repo) CountSwitchAccounts(ctx context.Context, code string) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Model(&model.FeatureSwitchAccount{}).Where("switch_code = ?", code).Count(&n).Error
	return n, err
}

// InsertSwitchAccount 把账号加进开关名单；已在名单里时什么都不写，inserted 为 false。
func (r *Repo) InsertSwitchAccount(ctx context.Context, code string, userID uuid.UUID, by *uuid.UUID) (bool, error) {
	res := r.d.Conn(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&model.FeatureSwitchAccount{
		SwitchCode: code,
		UserID:     userID,
		CreatedBy:  by,
	})
	return res.RowsAffected == 1, res.Error
}

// DeleteSwitchAccount 把账号移出开关名单；本来就不在时 deleted 为 false。
func (r *Repo) DeleteSwitchAccount(ctx context.Context, code string, userID uuid.UUID) (bool, error) {
	res := r.d.Conn(ctx).Where("switch_code = ? AND user_id = ?", code, userID).Delete(&model.FeatureSwitchAccount{})
	return res.RowsAffected == 1, res.Error
}
