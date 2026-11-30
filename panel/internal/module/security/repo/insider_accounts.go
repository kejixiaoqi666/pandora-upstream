package repo

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// 当前在组的账号：每人取最后一条事件（id 最大），动作是入组的才算。
const currentInsidersSQL = `SELECT id, user_id, action, reason, created_by, created_at FROM (
  SELECT DISTINCT ON (user_id) id, user_id, action, reason, created_by, created_at
  FROM guard_insider_account_events ORDER BY user_id, id DESC
) last WHERE action = 'add' ORDER BY id DESC`

// LockInsiderAccount 在当前事务里按账号加咨询锁，让同一账号的入组、移出排队执行（判断与插入之间不被插队）。
func (r *Repo) LockInsiderAccount(ctx context.Context, userID uuid.UUID) error {
	return r.d.Conn(ctx).Exec("SELECT pg_advisory_xact_lock(hashtextextended('guard:insider:' || ?::text, 0))", userID).Error
}

// InsiderAccountActive 回答账号现在是否在内鬼组里（最后一条事件是入组）。
func (r *Repo) InsiderAccountActive(ctx context.Context, userID uuid.UUID) (bool, error) {
	var action string
	err := r.d.Conn(ctx).Raw(
		"SELECT action FROM guard_insider_account_events WHERE user_id = ? ORDER BY id DESC LIMIT 1", userID,
	).Scan(&action).Error
	return action == model.InsiderActionAdd, err
}

// InsertInsiderAccountEvent 追加一条入组或移出事件。
func (r *Repo) InsertInsiderAccountEvent(ctx context.Context, ev model.InsiderAccountEvent) error {
	return r.d.Conn(ctx).Create(&ev).Error
}

// ListInsiderAccounts 列出当前在组的账号（各自最后一次入组的记录），新的在前。
func (r *Repo) ListInsiderAccounts(ctx context.Context) ([]model.InsiderAccountEvent, error) {
	var rows []model.InsiderAccountEvent
	err := r.d.Conn(ctx).Raw(currentInsidersSQL).Scan(&rows).Error
	return rows, err
}

// InsiderAccountIDs 返回当前在组的账号 id（进程内快照用）。
func (r *Repo) InsiderAccountIDs(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := r.ListInsiderAccounts(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.UserID)
	}
	return ids, nil
}
