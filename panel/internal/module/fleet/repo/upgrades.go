// 在线升级任务的读写；状态更新一律带旧状态条件，影响 0 行由 service 当作已被别处处理。
package repo

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/fleet/model"
)

// upgradeColumns 是读 server_instance_upgrades 一行的列清单（别名 u）。
const upgradeColumns = `u.id, u.server_id, u.instance_id, u.kind, u.target_version, u.target_serial, u.target_sha256,
 u.from_version, u.from_sha256, u.status, u.reason_code, u.detail, u.created_by,
 u.created_at, u.sent_at, u.staged_at, u.finished_at, u.deadline_at`

// ServerUpgradeInsert 是新建升级任务的一行（一台机器一行）。
type ServerUpgradeInsert struct {
	ServerID, InstanceID    uuid.UUID
	Kind                    string // upgrade（空串同 upgrade）或 revert
	TargetVersion           string
	TargetSerial            int64
	TargetSHA256            string
	FromVersion, FromSHA256 *string
	CreatedBy               *uuid.UUID
	CreatedAt, DeadlineAt   time.Time
}

type upgradeInsertReturned struct {
	ID         uuid.UUID `gorm:"column:id"`
	InstanceID uuid.UUID `gorm:"column:instance_id"`
}

// InsertServerUpgrades 批量插入 sent 任务，返回机器 id → 任务 id；已有未结束任务的机器被部分唯一索引挡下，不在返回里。
func (r *Repo) InsertServerUpgrades(ctx context.Context, rows []ServerUpgradeInsert) (map[uuid.UUID]uuid.UUID, error) {
	out := make(map[uuid.UUID]uuid.UUID)
	if len(rows) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(rows))
	args := make([]any, 0, len(rows)*10)
	for i, row := range rows {
		placeholders[i] = "(?, ?, ?, ?, ?, ?, ?, ?, 'sent', ?, ?, ?)"
		kind := row.Kind
		if kind == "" {
			kind = "upgrade"
		}
		args = append(args,
			row.ServerID, row.InstanceID, kind, row.TargetVersion, row.TargetSerial, row.TargetSHA256,
			row.FromVersion, row.FromSHA256, row.CreatedBy, row.CreatedAt, row.DeadlineAt,
		)
	}
	q := `INSERT INTO server_instance_upgrades
		(server_id, instance_id, kind, target_version, target_serial, target_sha256, from_version, from_sha256, status, created_by, created_at, deadline_at)
		VALUES ` + strings.Join(placeholders, ", ") + `
		ON CONFLICT (instance_id) WHERE status IN ('sent', 'staged') DO NOTHING
		RETURNING id, instance_id`
	var returned []upgradeInsertReturned
	if err := r.d.Conn(ctx).Raw(q, args...).Scan(&returned).Error; err != nil {
		return nil, err
	}
	for _, row := range returned {
		out[row.InstanceID] = row.ID
	}
	return out, nil
}

// latestUpgradeOrder 定一台机器的「最近一次任务」（别名 u）：被节点以 busy 拒掉的排在后面，只有它们时才取它们。
// 旧任务超时后重发、节点还在跑旧任务时会对新任务回 busy：新任务没执行，机器的结局（成功、随后装回旧版）都回报在旧任务上，
// 最近一次要是那条 busy，旧任务的结局就看不见、Hello 对账也翻不到它。
// draining（上一代还在排空，整次推迟、没有在跑的旧任务）不在此列：它就是这台这次的结局，显示与汇总要看得见，
// 否则多机服务器里一台被推迟、另一台升成，汇总会只剩成功的那台（12-14 审查）。
const latestUpgradeOrder = `(u.status = 'failed' AND u.reason_code IS NOT DISTINCT FROM 'busy'), u.created_at DESC, u.id DESC`

// executedUpgradeOrder 是「最近一次真正执行的任务」：busy 与 draining 都没执行，排在后面。
// 退回资格（退回到最近一次成功升级之前）与 Hello 对账超时任务用它：推迟过一次不能把可退回的成功升级遮掉。
const executedUpgradeOrder = `(u.status = 'failed' AND u.reason_code IN ('busy', 'draining')), u.created_at DESC, u.id DESC`

// LatestInstanceUpgrades 取这些服务器下每台机器最近一次升级任务（latestUpgradeOrder）；ids 为空返回空。已下线机器的过滤在 service（身份归 node）。
func (r *Repo) LatestInstanceUpgrades(ctx context.Context, serverIDs []uuid.UUID) ([]model.ServerUpgrade, error) {
	return r.latestPerInstance(ctx, serverIDs, latestUpgradeOrder)
}

// LatestExecutedUpgrades 同 LatestInstanceUpgrades，但按 executedUpgradeOrder 取（退回资格用）。
func (r *Repo) LatestExecutedUpgrades(ctx context.Context, serverIDs []uuid.UUID) ([]model.ServerUpgrade, error) {
	return r.latestPerInstance(ctx, serverIDs, executedUpgradeOrder)
}

func (r *Repo) latestPerInstance(ctx context.Context, serverIDs []uuid.UUID, order string) ([]model.ServerUpgrade, error) {
	if len(serverIDs) == 0 {
		return nil, nil
	}
	var rows []model.ServerUpgrade
	err := r.d.Conn(ctx).Raw(
		`SELECT DISTINCT ON (u.instance_id) `+upgradeColumns+`
		 FROM server_instance_upgrades u WHERE u.server_id IN ?
		 ORDER BY u.instance_id, `+order, serverIDs,
	).Scan(&rows).Error
	return rows, err
}

// MarkServerUpgradeSent 记任务排进发送队列的时刻；sent_at 已有则不改。
func (r *Repo) MarkServerUpgradeSent(ctx context.Context, id uuid.UUID, at time.Time) error {
	return r.d.Conn(ctx).Exec(
		`UPDATE server_instance_upgrades SET sent_at = ? WHERE id = ? AND sent_at IS NULL`, at, id,
	).Error
}

// StageServerUpgrade 把这台机器的 sent 任务标为 staged；返回是否改到行。
func (r *Repo) StageServerUpgrade(ctx context.Context, id, serverID, instanceID uuid.UUID, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE server_instance_upgrades SET status = 'staged', staged_at = ?
		 WHERE id = ? AND server_id = ? AND instance_id = ? AND status = 'sent'`, at, id, serverID, instanceID,
	)
	return res.RowsAffected > 0, res.Error
}

// FinishServerUpgrade 把这台机器的任务从 from 里的状态标为结束态；返回是否改到行。
func (r *Repo) FinishServerUpgrade(ctx context.Context, id, serverID, instanceID uuid.UUID, from []string, to string, reason, detail *string, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE server_instance_upgrades SET status = ?, reason_code = ?, detail = ?, finished_at = ?
		 WHERE id = ? AND server_id = ? AND instance_id = ? AND status IN ?`,
		to, reason, detail, at, id, serverID, instanceID, from,
	)
	return res.RowsAffected > 0, res.Error
}

// SucceedServerUpgradeBySHA 按这台机器自报的摘要把它目标一致的任务标为 succeeded：未结束的，或这台机器最近一次已超时的
// （节点慢、worker 积压时面板先判了超时，随后新进程才连上）；历史上更早的超时不翻。「最近一次」按 executedUpgradeOrder。返回是否改到行。
func (r *Repo) SucceedServerUpgradeBySHA(ctx context.Context, serverID, instanceID uuid.UUID, sha string, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE server_instance_upgrades SET status = 'succeeded', reason_code = NULL, detail = NULL, finished_at = ?
		 WHERE server_id = ? AND instance_id = ? AND target_sha256 = ?
		   AND (status IN ('sent', 'staged')
		        OR (status = 'timed_out' AND id = (
		              SELECT id FROM server_instance_upgrades u WHERE u.instance_id = ? ORDER BY `+executedUpgradeOrder+` LIMIT 1)))`,
		at, serverID, instanceID, sha, instanceID,
	)
	return res.RowsAffected > 0, res.Error
}

// TimeoutServerUpgrades 把过了 deadline 的未结束任务标为 timed_out；返回涉及的 server_id（可能重复）。
func (r *Repo) TimeoutServerUpgrades(ctx context.Context, now time.Time, limit int) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := r.d.Conn(ctx).Raw(`
		UPDATE server_instance_upgrades SET status = 'timed_out', finished_at = ?
		WHERE id IN (
			SELECT id FROM server_instance_upgrades
			WHERE status IN ('sent', 'staged') AND deadline_at < ?
			ORDER BY deadline_at LIMIT ? FOR UPDATE SKIP LOCKED
		) AND status IN ('sent', 'staged')
		RETURNING server_id`, now, now, limit).Scan(&ids).Error
	if err != nil {
		return nil, err
	}
	if ids == nil {
		return []uuid.UUID{}, nil
	}
	return ids, nil
}
