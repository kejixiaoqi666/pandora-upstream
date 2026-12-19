// 节点端收敛的设置（fleet_rollout 单行、fleet_rollout_excluded）与它要从任务表读的两样事实。
package repo

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/fleet/model"
)

// errRolloutRowMissing：fleet_rollout 那一行由迁移 00242 插入，读不到说明库被手工动过。
var errRolloutRowMissing = errors.New("fleet_rollout 没有 id = 1 的行")

type rolloutScanRow struct {
	model.Rollout
	PilotsText string `gorm:"column:pilots_text"`
}

// LoadRollout 读 fleet_rollout 那一行；forUpdate 为真时加行锁（改之前在事务里先锁再读）。
func (r *Repo) LoadRollout(ctx context.Context, forUpdate bool) (model.Rollout, error) {
	// Raw 不套用 clause.Locking，FOR UPDATE 直接写进 SQL
	q := `SELECT mode, follow, target_manifest_sha, target_version, target_serial, target_since,
	             array_to_string(pilots, ',') AS pilots_text, updated_at
	        FROM fleet_rollout WHERE id = 1`
	if forUpdate {
		q += " FOR UPDATE"
	}
	var rows []rolloutScanRow
	if err := r.d.Conn(ctx).Raw(q).Scan(&rows).Error; err != nil {
		return model.Rollout{}, err
	}
	if len(rows) == 0 {
		return model.Rollout{}, errRolloutRowMissing
	}
	out := rows[0].Rollout
	out.Pilots = []uuid.UUID{}
	if rows[0].PilotsText != "" {
		for _, raw := range strings.Split(rows[0].PilotsText, ",") {
			id, err := uuid.Parse(raw)
			if err != nil {
				return model.Rollout{}, err
			}
			out.Pilots = append(out.Pilots, id)
		}
	}
	return out, nil
}

// RolloutTarget 是要写进 fleet_rollout 的目标；ManifestSHA 为空 = 清空四列。
type RolloutTarget struct {
	ManifestSHA, Version string
	Serial               int64
	Since                time.Time
}

// RolloutPatch 是对 fleet_rollout 那一行的修改：nil 的字段不动。
type RolloutPatch struct {
	Mode   *string
	Follow *bool
	Pilots *[]uuid.UUID
	Target *RolloutTarget
}

// UpdateRollout 只改 p 里给出的字段，同时把 updated_at 写成 at。
func (r *Repo) UpdateRollout(ctx context.Context, p RolloutPatch, at time.Time) error {
	set := []string{"updated_at = ?"}
	args := []any{at}
	if p.Mode != nil {
		set = append(set, "mode = ?")
		args = append(args, *p.Mode)
	}
	if p.Follow != nil {
		set = append(set, "follow = ?")
		args = append(args, *p.Follow)
	}
	if p.Pilots != nil {
		ids := make([]string, len(*p.Pilots))
		for i, id := range *p.Pilots {
			ids[i] = id.String()
		}
		set = append(set, "pilots = CAST(? AS uuid[])")
		args = append(args, "{"+strings.Join(ids, ",")+"}")
	}
	if t := p.Target; t != nil {
		if t.ManifestSHA == "" {
			set = append(set, "target_manifest_sha = NULL, target_version = NULL, target_serial = NULL, target_since = NULL")
		} else {
			set = append(set, "target_manifest_sha = ?, target_version = ?, target_serial = ?, target_since = ?")
			args = append(args, t.ManifestSHA, t.Version, t.Serial, t.Since)
		}
	}
	res := r.d.Conn(ctx).Exec(`UPDATE fleet_rollout SET `+strings.Join(set, ", ")+` WHERE id = 1`, args...)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errRolloutRowMissing
	}
	return nil
}

// ListRolloutExcluded 列出暂不升的服务器（先加的在前）。
func (r *Repo) ListRolloutExcluded(ctx context.Context) ([]model.RolloutExcluded, error) {
	var rows []model.RolloutExcluded
	err := r.d.Conn(ctx).Raw(
		`SELECT server_id, reason, created_at FROM fleet_rollout_excluded ORDER BY created_at, server_id`,
	).Scan(&rows).Error
	return rows, err
}

// UpsertRolloutExcluded 把服务器加进暂不升名单；已在名单里就只更新原因。
func (r *Repo) UpsertRolloutExcluded(ctx context.Context, serverID uuid.UUID, reason string, at time.Time) error {
	return r.d.Conn(ctx).Exec(
		`INSERT INTO fleet_rollout_excluded (server_id, reason, created_at) VALUES (?, ?, ?)
		 ON CONFLICT (server_id) DO UPDATE SET reason = EXCLUDED.reason`, serverID, reason, at,
	).Error
}

// DeleteRolloutExcluded 把服务器移出暂不升名单；返回它原来在不在名单里。
func (r *Repo) DeleteRolloutExcluded(ctx context.Context, serverID uuid.UUID) (bool, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM fleet_rollout_excluded WHERE server_id = ?`, serverID)
	return res.RowsAffected > 0, res.Error
}

// RolloutJob 是一台机器对当前目标的一次任务里收敛要看的几列。Kind 是 upgrade（升到这个目标）或 revert（从这个目标退回）。
type RolloutJob struct {
	InstanceID uuid.UUID  `gorm:"column:instance_id"`
	Kind       string     `gorm:"column:kind"`
	Status     string     `gorm:"column:status"`
	ReasonCode *string    `gorm:"column:reason_code"`
	FinishedAt *time.Time `gorm:"column:finished_at"`
}

// RolloutJobs 取对这个目标的任务（target_serial = serial、建于 since 及之后），按机器分组，每台新的在前。
// 退回任务的 target_serial 记的是被退回的那次升级的目标序号（service 的 RequestReverts），所以同一个条件取到的就是「从这个目标退回」。
func (r *Repo) RolloutJobs(ctx context.Context, serial int64, since time.Time) (map[uuid.UUID][]RolloutJob, error) {
	var rows []RolloutJob
	err := r.d.Conn(ctx).Raw(
		`SELECT u.instance_id, u.kind, u.status, u.reason_code, u.finished_at
		   FROM server_instance_upgrades u
		  WHERE u.target_serial = ? AND u.created_at >= ?
		  ORDER BY u.instance_id, u.created_at DESC, u.id DESC`, serial, since,
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID][]RolloutJob)
	for _, row := range rows {
		out[row.InstanceID] = append(out[row.InstanceID], row)
	}
	return out, nil
}

type lastSucceededRow struct {
	InstanceID uuid.UUID `gorm:"column:instance_id"`
	FinishedAt time.Time `gorm:"column:finished_at"`
}

// LastSucceededUpgrades 取每台机器最近一次成功的升级（不论目标；退回任务不算）的完成时刻。
func (r *Repo) LastSucceededUpgrades(ctx context.Context) (map[uuid.UUID]time.Time, error) {
	var rows []lastSucceededRow
	err := r.d.Conn(ctx).Raw(
		`SELECT u.instance_id, max(u.finished_at) AS finished_at
		   FROM server_instance_upgrades u
		  WHERE u.kind = 'upgrade' AND u.status = 'succeeded'
		  GROUP BY u.instance_id`,
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]time.Time, len(rows))
	for _, row := range rows {
		out[row.InstanceID] = row.FinishedAt
	}
	return out, nil
}
