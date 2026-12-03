package repo

// 防御层后台开关（迁移 00072_node_defense_settings.sql，单行表）与按权限组的覆盖
// （迁移 00081_node_defense_group_settings.sql）。

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// DefenseSettingsRow 是防御开关的当前值。PushRevision 是下发给节点用的有效修订号：
// 所有开关行（全局与各池覆盖）共用一条序列，只增不减，见迁移 00081 的说明。
type DefenseSettingsRow struct {
	Mode          string     `gorm:"column:mode"`
	Level2        string     `gorm:"column:level2"`
	Level3        string     `gorm:"column:level3"`
	Level4        string     `gorm:"column:level4"`
	Level5        string     `gorm:"column:level5"`
	Revision      int64      `gorm:"column:revision"`
	PushRevision  int64      `gorm:"column:push_revision"`
	GroupRevision int64      `gorm:"column:group_revision"`
	UpdatedAt     time.Time  `gorm:"column:updated_at"`
	UpdatedBy     *uuid.UUID `gorm:"column:updated_by"`
	Note          string     `gorm:"column:note"`
}

// DefenseGroupSettingsRow 是一个权限组对防御开关的覆盖。
type DefenseGroupSettingsRow struct {
	PoolID       uuid.UUID  `gorm:"column:pool_id"`
	Mode         string     `gorm:"column:mode"`
	Level2       string     `gorm:"column:level2"`
	Level3       string     `gorm:"column:level3"`
	Level4       string     `gorm:"column:level4"`
	Level5       string     `gorm:"column:level5"`
	Revision     int64      `gorm:"column:revision"`
	PushRevision int64      `gorm:"column:push_revision"`
	Note         string     `gorm:"column:note"`
	UpdatedAt    time.Time  `gorm:"column:updated_at"`
	UpdatedBy    *uuid.UUID `gorm:"column:updated_by"`
}

const defenseSettingsCols = `mode, level2, level3, level4, level5, revision, push_revision, group_revision, updated_at, updated_by, note`

// GetDefenseSettings 读当前开关。迁移已插入那一行，读不到按错误处理。
func (r *Repo) GetDefenseSettings(ctx context.Context) (DefenseSettingsRow, error) {
	var out DefenseSettingsRow
	res := r.d.Conn(ctx).Raw(`
		SELECT ` + defenseSettingsCols + `
		  FROM node_defense_settings WHERE id`).Scan(&out)
	if res.Error == nil && res.RowsAffected == 0 {
		// Scan 读到 0 行不报错、留下全空的一行；空的档位不是 off，调用方会把它当成开着
		return out, errors.New("security: node_defense_settings 没有那一行")
	}
	return out, res.Error
}

// UpdateDefenseSettings 在调用方的事务里改开关，版号与下发修订号各加一（后者从共享序列取），返回新值。
// 取值合法性由库的 CHECK 兜底。
func (r *Repo) UpdateDefenseSettings(ctx context.Context, in DefenseSettingsRow, by *uuid.UUID, at time.Time) (DefenseSettingsRow, error) {
	var out DefenseSettingsRow
	err := r.d.Conn(ctx).Raw(`
		UPDATE node_defense_settings
		   SET mode = ?, level2 = ?, level3 = ?, level4 = ?, level5 = ?,
		       revision = revision + 1, push_revision = nextval('node_defense_settings_push_seq'),
		       updated_at = ?, updated_by = ?, note = ?
		 WHERE id
		RETURNING `+defenseSettingsCols,
		in.Mode, in.Level2, in.Level3, in.Level4, in.Level5, at, by, in.Note).Scan(&out).Error
	return out, err
}

// ListDefenseGroupSettings 读全部权限组覆盖。池名、池状态与排序由服务层经 node 补（池被删时外键已级联删掉覆盖）。
func (r *Repo) ListDefenseGroupSettings(ctx context.Context) ([]DefenseGroupSettingsRow, error) {
	var out []DefenseGroupSettingsRow
	err := r.d.Conn(ctx).Raw(`
		SELECT pool_id, mode, level2, level3, level4, level5, revision, push_revision, note, updated_at, updated_by
		  FROM node_defense_group_settings`).Scan(&out).Error
	return out, err
}

// GetDefenseGroupSettings 读一个池的覆盖（池名与池状态由服务层经 node 补）；没有覆盖时 found 为 false。
func (r *Repo) GetDefenseGroupSettings(ctx context.Context, poolID uuid.UUID) (DefenseGroupSettingsRow, bool, error) {
	var rows []DefenseGroupSettingsRow
	err := r.d.Conn(ctx).Raw(`
		SELECT pool_id, mode, level2, level3, level4, level5, revision, push_revision, note, updated_at, updated_by
		  FROM node_defense_group_settings
		 WHERE pool_id = ?`, poolID).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return DefenseGroupSettingsRow{}, false, err
	}
	return rows[0], true, nil
}

// DeleteDefenseGroupSettings 撤掉一个池的覆盖；返回是否真的删了一行。
func (r *Repo) DeleteDefenseGroupSettings(ctx context.Context, poolID uuid.UUID) (bool, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM node_defense_group_settings WHERE pool_id = ?`, poolID)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// UpsertDefenseGroupSettings 写一个池的覆盖：没有就插（版号 1），有就改并加版号，下发修订号都从共享序列取。
func (r *Repo) UpsertDefenseGroupSettings(ctx context.Context, in DefenseGroupSettingsRow, by *uuid.UUID, at time.Time) (DefenseGroupSettingsRow, error) {
	var out DefenseGroupSettingsRow
	err := r.d.Conn(ctx).Raw(`
		INSERT INTO node_defense_group_settings AS g
		       (pool_id, mode, level2, level3, level4, level5, note, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (pool_id) DO UPDATE
		   SET mode = EXCLUDED.mode, level2 = EXCLUDED.level2, level3 = EXCLUDED.level3,
		       level4 = EXCLUDED.level4, level5 = EXCLUDED.level5, note = EXCLUDED.note,
		       revision = g.revision + 1, push_revision = nextval('node_defense_settings_push_seq'),
		       updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by
		RETURNING pool_id, mode, level2, level3, level4, level5, revision, push_revision, note, updated_at, updated_by`,
		in.PoolID, in.Mode, in.Level2, in.Level3, in.Level4, in.Level5, in.Note, at, by).Scan(&out).Error
	return out, err
}

// BumpDefenseGroupRevision 在调用方的事务里记录一次池覆盖变动：group_revision 加一，
// push_revision 同时前进到共享序列的下一个值。撤覆盖时服务器的有效修订号会从「被撤那条的 push_revision」
// 退回更早的值，只有让全局这一行也前进，有效修订号才对所有服务器都单调递增。
func (r *Repo) BumpDefenseGroupRevision(ctx context.Context) error {
	return r.d.Conn(ctx).Exec(`
		UPDATE node_defense_settings
		   SET group_revision = group_revision + 1,
		       push_revision = nextval('node_defense_settings_push_seq')
		 WHERE id`).Error
}

// DefenseEffRow 是一台服务器某时刻的有效开关（全局与它挂着的各池覆盖逐级取最保守的一档）。
// Pools 是参与合并的池覆盖条数；有覆盖时 PushRevision 是覆盖里最大的下发修订号，否则是全局的。
type DefenseEffRow struct {
	ServerID     uuid.UUID `gorm:"column:server_id"`
	Mode         string    `gorm:"column:mode"`
	Level2       string    `gorm:"column:level2"`
	Level3       string    `gorm:"column:level3"`
	Level4       string    `gorm:"column:level4"`
	Level5       string    `gorm:"column:level5"`
	PushRevision int64     `gorm:"column:push_revision"`
	Pools        int64     `gorm:"column:pools"`
}

// defenseUnrank 把若干档合成一档（取最保守的）：入参是 0/1/2 列（列名 r），出参是 off / monitor / enforce。
// 先映射成数字再取最小值，SQL 里字符串 min 是字典序，不能用。
const defenseUnrank = `CASE WHEN min(r) = 0 THEN 'off' WHEN min(r) = 1 THEN 'monitor' ELSE 'enforce' END`

func defenseRankOf(alias, col string) string {
	return `CASE ` + alias + `.` + col + ` WHEN 'off' THEN 0 WHEN 'monitor' THEN 1 ELSE 2 END`
}

// ServerPool 是一台服务器挂在一个权限组上（经它未删除的节点），由 node 给出。
type ServerPool struct {
	ServerID uuid.UUID `json:"server_id"`
	PoolID   uuid.UUID `json:"pool_id"`
}

// effectiveDefenseQuery 是一条 SELECT，每台服务器一行有效开关。两个 JSON 参数：服务器 id 数组、(服务器, 池) 对数组，
// 都由 node 给出（未删除的服务器、它们未删除节点所在的池）；本表只读防御开关。
// 不能用临时表：运行角色没有 TEMPORARY 权限（deploy/configure-app-role.sql 明确收回）。
// 合并规则与 pdnd 的 defense_panel.go 一致：全局与它挂着的各池覆盖，逐级取最保守的一档；
// 没有覆盖的服务器就是全局那一档。
func effectiveDefenseQuery() string {
	level := func(col string) string {
		return "COALESCE((SELECT " + defenseUnrank +
			" FROM (SELECT " + defenseRankOf("g", col) + " AS r FROM pool_rows g WHERE g.server_id = s.server_id" +
			" UNION ALL SELECT " + defenseRankOf("base", col) + ") lv), 'enforce')"
	}
	return "WITH base AS (SELECT " + defenseSettingsCols + " FROM node_defense_settings WHERE id),\n" +
		"pool_rows AS (\n" +
		"  SELECT p.server_id, g.mode, g.level2, g.level3, g.level4, g.level5, g.push_revision\n" +
		"    FROM (SELECT DISTINCT server_id, pool_id FROM jsonb_to_recordset((?)::jsonb) AS x(server_id uuid, pool_id uuid)) p\n" +
		"    JOIN node_defense_group_settings g ON g.pool_id = p.pool_id\n" +
		")\n" +
		"SELECT s.server_id,\n" +
		"       " + level("mode") + " AS mode,\n" +
		"       " + level("level2") + " AS level2,\n" +
		"       " + level("level3") + " AS level3,\n" +
		"       " + level("level4") + " AS level4,\n" +
		"       " + level("level5") + " AS level5,\n" +
		"       GREATEST(base.push_revision, COALESCE((SELECT max(push_revision) FROM pool_rows WHERE pool_rows.server_id = s.server_id), 0)) AS push_revision,\n" +
		"       (SELECT count(*) FROM pool_rows WHERE pool_rows.server_id = s.server_id) AS pools\n" +
		"  FROM (SELECT DISTINCT (jsonb_array_elements_text((?)::jsonb))::uuid AS server_id) s\n" +
		"  CROSS JOIN base"
}

// EffectiveDefense 读全局开关与各覆盖，算出这些服务器各自的有效开关。servers 是要算的服务器（node 已滤掉删除的），
// pairs 是它们挂着的池。
func (r *Repo) EffectiveDefense(ctx context.Context, servers []uuid.UUID, pairs []ServerPool) (map[uuid.UUID]DefenseEffRow, error) {
	out := map[uuid.UUID]DefenseEffRow{}
	if len(servers) == 0 {
		return out, nil
	}
	// 两个参数都作为 JSON 传入：gorm 的 ? 展开会把切片当成元组，数组参数在这个位置用不了。
	ids, err := jsonArray(servers)
	if err != nil {
		return nil, err
	}
	pp, err := jsonArray(pairs)
	if err != nil {
		return nil, err
	}
	var rows []DefenseEffRow
	if err := r.d.Conn(ctx).Raw(effectiveDefenseQuery(), pp, ids).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ServerID] = row
	}
	return out, nil
}
