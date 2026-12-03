package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// 观察组的哨兵错误：组不存在、开着的组重名。
var (
	ErrWatchGroupNotFound = errors.New("guard: watch group not found")
	ErrWatchGroupNameUsed = errors.New("guard: watch group name used")
)

var watchErrs = db.ConstraintErrors{ByName: map[string]error{
	"guard_watch_groups_open_name_key": ErrWatchGroupNameUsed,
}}

func mapWatchErr(err error) error { return watchErrs.Map(err) }

// 每份订阅的最后一条观察组事件；入组的才算在组里。
const currentWatchMembersSQL = `SELECT id, subscription_id, user_id, group_id, action, reason, created_by, created_at FROM (
  SELECT DISTINCT ON (subscription_id) id, subscription_id, user_id, group_id, action, reason, created_by, created_at
  FROM guard_watch_member_events ORDER BY subscription_id, id DESC
) last WHERE action = 'join'`

// ListWatchGroups 列出观察组；includeClosed 为假时只列开着的。新建的在前。
func (r *Repo) ListWatchGroups(ctx context.Context, includeClosed bool) ([]model.WatchGroup, error) {
	q := r.d.Conn(ctx).Model(&model.WatchGroup{})
	if !includeClosed {
		q = q.Where("closed_at IS NULL")
	}
	var rows []model.WatchGroup
	err := q.Order("id DESC").Find(&rows).Error
	return rows, mapWatchErr(err)
}

// GetWatchGroupForUpdate 在当前事务里锁住并读出一个观察组；找不到回 ErrNotFound。
func (r *Repo) GetWatchGroupForUpdate(ctx context.Context, id int64) (model.WatchGroup, error) {
	var g model.WatchGroup
	err := r.d.Conn(ctx).Raw(`SELECT * FROM guard_watch_groups WHERE id = ? FOR UPDATE`, id).Scan(&g).Error
	if err == nil && g.ID == 0 {
		return g, ErrWatchGroupNotFound
	}
	return g, mapWatchErr(err)
}

// CreateWatchGroup 新建一个观察组，回填 ID。
func (r *Repo) CreateWatchGroup(ctx context.Context, g *model.WatchGroup) error {
	return mapWatchErr(r.d.Conn(ctx).Create(g).Error)
}

// UpdateWatchGroup 改名称与备注。
func (r *Repo) UpdateWatchGroup(ctx context.Context, id int64, name, note string, at time.Time) error {
	return mapWatchErr(r.d.Conn(ctx).Model(&model.WatchGroup{}).Where("id = ?", id).
		Updates(map[string]any{"name": name, "note": note, "updated_at": at}).Error)
}

// CloseWatchGroup 关掉一个观察组（诱饵配置一并删掉）。
func (r *Repo) CloseWatchGroup(ctx context.Context, id int64, at time.Time) error {
	c := r.d.Conn(ctx)
	if err := c.Where("group_id = ?", id).Delete(&model.WatchBait{}).Error; err != nil {
		return mapWatchErr(err)
	}
	return mapWatchErr(c.Model(&model.WatchGroup{}).Where("id = ?", id).
		Updates(map[string]any{"closed_at": at, "updated_at": at}).Error)
}

// ReplaceWatchBaits 整组替换诱饵配置。
func (r *Repo) ReplaceWatchBaits(ctx context.Context, groupID int64, baits []model.WatchBait) error {
	c := r.d.Conn(ctx)
	if err := c.Where("group_id = ?", groupID).Delete(&model.WatchBait{}).Error; err != nil {
		return mapWatchErr(err)
	}
	if len(baits) == 0 {
		return nil
	}
	return mapWatchErr(c.Create(&baits).Error)
}

// AllWatchBaits 读开着的观察组的全部诱饵配置（快照用）。
func (r *Repo) AllWatchBaits(ctx context.Context) ([]model.WatchBait, error) {
	var rows []model.WatchBait
	err := r.d.Conn(ctx).Raw(`SELECT b.group_id, b.real_host, b.bait_host, b.bait_port
  FROM guard_watch_group_baits b JOIN guard_watch_groups g ON g.id = b.group_id
 WHERE g.closed_at IS NULL ORDER BY b.group_id, b.real_host`).Scan(&rows).Error
	return rows, mapWatchErr(err)
}

// LockWatchSubscription 在当前事务里按订阅加咨询锁，让同一订阅的入组、放回排队执行。
func (r *Repo) LockWatchSubscription(ctx context.Context, subID uuid.UUID) error {
	return r.d.Conn(ctx).Exec("SELECT pg_advisory_xact_lock(hashtextextended('guard:watch:' || ?::text, 0))", subID).Error
}

// WatchGroupOf 回答订阅现在在哪个观察组（最后一条事件是入组时的组），不在组里回 nil。
func (r *Repo) WatchGroupOf(ctx context.Context, subID uuid.UUID) (*int64, error) {
	var ev model.WatchMemberEvent
	err := r.d.Conn(ctx).Raw(
		"SELECT id, group_id, action FROM guard_watch_member_events WHERE subscription_id = ? ORDER BY id DESC LIMIT 1", subID,
	).Scan(&ev).Error
	if err != nil || ev.Action != model.WatchActionJoin {
		return nil, mapWatchErr(err)
	}
	return ev.GroupID, nil
}

// InsertWatchMemberEvent 追加一条成员事件。
func (r *Repo) InsertWatchMemberEvent(ctx context.Context, ev model.WatchMemberEvent) error {
	return mapWatchErr(r.d.Conn(ctx).Create(&ev).Error)
}

// CurrentWatchMembers 列出当前在观察组里的订阅（各自最后一次入组的记录）；groupID 非 0 时只列这一组。新入组的在前。
func (r *Repo) CurrentWatchMembers(ctx context.Context, groupID int64) ([]model.WatchMemberEvent, error) {
	var rows []model.WatchMemberEvent
	q := currentWatchMembersSQL
	var args []any
	if groupID != 0 {
		q += " AND group_id = ?"
		args = append(args, groupID)
	}
	err := r.d.Conn(ctx).Raw(q+" ORDER BY id DESC", args...).Scan(&rows).Error
	return rows, mapWatchErr(err)
}

// WatchMemberUser 取订阅在观察组事件里记的属主（离组事件沿用入组时的 user_id）。
func (r *Repo) WatchMemberUser(ctx context.Context, subID uuid.UUID) (uuid.UUID, error) {
	var ev model.WatchMemberEvent
	err := r.d.Conn(ctx).Raw(
		"SELECT id, user_id FROM guard_watch_member_events WHERE subscription_id = ? ORDER BY id DESC LIMIT 1", subID,
	).Scan(&ev).Error
	return ev.UserID, mapWatchErr(err)
}
