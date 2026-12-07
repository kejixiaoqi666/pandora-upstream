package service

// 防御层的后台开关（期望模式）。面板存一份，修改时审计、推进修订号并让在线会话重算（走配置纪元），
// 节点回报已应用的修订号与各级实际生效的状态，总览页据此显示「期望 vs 实际」。
// 节点本机 defense.json 的总开关是上限：本机写 off，面板设什么都不会生效（docs/node-defense/DESIGN.md I5）。

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 开关取值。
const (
	DefenseModeOff     = "off"
	DefenseModeMonitor = "monitor"
	DefenseModeEnforce = "enforce"
)

// ActionDefenseSettingsUpdate 是修改防御开关的审计动作（前端 security/audit-actions.ts 的 ACTION_NAMES 要有同名项）。
const ActionDefenseSettingsUpdate = "node.defense_settings.update"

// DefenseSettings 是防御开关。Note 是最近一次修改的原因。
// Revision 是下发给节点、与节点回报的 applied_revision 对账的修订号（全局与各池覆盖共用的只增序列）；
// RowRevision 是全局这一行的展示版号（后台「第 N 版」），GroupRevision 是有池覆盖变动的次数。
type DefenseSettings struct {
	Mode          string
	Level2        string
	Level3        string
	Level4        string
	Level5        string
	Revision      int64
	RowRevision   int64
	GroupRevision int64
	Note          string
	UpdatedAt     time.Time
	UpdatedBy     *uuid.UUID
}

// DefenseSettingsInput 是修改请求的内容。Note 必填：这个开关影响全部节点，审记得能回答「为什么」。
type DefenseSettingsInput struct {
	Mode, Level2, Level3, Level4, Level5 string
	Note                                 string
}

func validDefenseMode(m string) bool {
	return m == DefenseModeOff || m == DefenseModeMonitor || m == DefenseModeEnforce
}

func defenseSettingsFrom(r repo.DefenseSettingsRow) DefenseSettings {
	return DefenseSettings{
		Mode: r.Mode, Level2: r.Level2, Level3: r.Level3, Level4: r.Level4, Level5: r.Level5,
		Revision: r.PushRevision, RowRevision: r.Revision, GroupRevision: r.GroupRevision,
		Note: r.Note, UpdatedAt: r.UpdatedAt.UTC(), UpdatedBy: r.UpdatedBy,
	}
}

// DefenseSettings 读当前开关。
func (s *Service) DefenseSettings(ctx context.Context) (DefenseSettings, error) {
	r, err := s.repo.GetDefenseSettings(ctx)
	if err != nil {
		return DefenseSettings{}, err
	}
	return defenseSettingsFrom(r), nil
}

// UpdateDefenseSettings 校验并保存开关：五个取值任何一个不合法整份拒绝（422，带字段名）；原因选填（≤200 字，会进审计）；
// 内容没变也不推进修订号。保存、审计在同一个事务里，提交后推进配置纪元，在线会话据此重算并下发。
func (s *Service) UpdateDefenseSettings(ctx context.Context, in DefenseSettingsInput) (DefenseSettings, error) {
	fields := map[string]string{}
	for name, v := range map[string]string{"mode": in.Mode, "level2": in.Level2, "level3": in.Level3, "level4": in.Level4, "level5": in.Level5} {
		if !validDefenseMode(v) {
			fields[name] = "取值只能是 off、monitor 或 enforce"
		}
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > defenseRuleNoteMax {
		fields["note"] = "原因最多 200 字"
	}
	if len(fields) > 0 {
		return DefenseSettings{}, &errs.Error{Code: errs.ValidationFailed, Message: "防御开关取值不合法", Fields: fields}
	}
	var by *uuid.UUID
	if p, ok := authn.From(ctx); ok {
		id := p.UserID
		by = &id
	}
	var out DefenseSettings
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		old, err := s.repo.GetDefenseSettings(ctx)
		if err != nil {
			return err
		}
		next := repo.DefenseSettingsRow{Mode: in.Mode, Level2: in.Level2, Level3: in.Level3, Level4: in.Level4, Level5: in.Level5, Note: note}
		if old.Mode == next.Mode && old.Level2 == next.Level2 && old.Level3 == next.Level3 && old.Level4 == next.Level4 && old.Level5 == next.Level5 {
			out = defenseSettingsFrom(old)
			return nil
		}
		row, err := s.repo.UpdateDefenseSettings(ctx, next, by, s.clock().UTC().Truncate(time.Microsecond))
		if err != nil {
			return err
		}
		out = defenseSettingsFrom(row)
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefenseSettingsUpdate, ResourceType: "node_defense",
			Data: map[string]any{
				"revision":      row.Revision,
				"push_revision": row.PushRevision,
				// 用 reason 而不是 note：审计列表把 data->>'reason' 直接显示成「原因」，note 只进展开详情
				"reason": note,
				"from":   map[string]any{"mode": old.Mode, "level2": old.Level2, "level3": old.Level3, "level4": old.Level4, "level5": old.Level5},
				"to":     map[string]any{"mode": row.Mode, "level2": row.Level2, "level3": row.Level3, "level4": row.Level4, "level5": row.Level5},
			},
		}); err != nil {
			return err
		}
		s.nodes.MarkConfigChanged(ctx)
		return nil
	})
	if err != nil {
		return DefenseSettings{}, err
	}
	return out, nil
}

// DefenseGroupSettings 是一个权限组的防御开关覆盖。Revision 是这一行的版号，Effective 是下发用的修订号。
type DefenseGroupSettings struct {
	PoolID    uuid.UUID
	PoolName  string
	Mode      string
	Level2    string
	Level3    string
	Level4    string
	Level5    string
	Revision  int64
	Note      string
	UpdatedAt time.Time
	UpdatedBy *uuid.UUID
	// Disabled 为真表示池已停用：覆盖仍然生效于池里还没删的节点，但要提示
	Disabled bool
}

// DefenseGroupInput 是写池覆盖的请求：五个取值整份替换，原因选填。
type DefenseGroupInput struct {
	PoolID uuid.UUID
	Mode   string
	Level2 string
	Level3 string
	Level4 string
	Level5 string
	Note   string
}

// ActionDefenseGroupSettingsUpdate / Delete 是池覆盖的审计动作（前端 security/audit-actions.ts 的 ACTION_NAMES 要有同名项）。
const (
	ActionDefenseGroupSettingsUpdate = "node.defense_group_settings.update"
	ActionDefenseGroupSettingsDelete = "node.defense_group_settings.delete"
)

// defenseGroupValid 校验池覆盖的取值与原因，返回按字段的错误（空即通过）。
func defenseGroupValid(in DefenseGroupInput) (map[string]string, string) {
	fields := map[string]string{}
	for name, v := range map[string]string{"mode": in.Mode, "level2": in.Level2, "level3": in.Level3, "level4": in.Level4, "level5": in.Level5} {
		if !validDefenseMode(v) {
			fields[name] = "取值只能是 off、monitor 或 enforce"
		}
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > defenseRuleNoteMax {
		fields["note"] = "原因最多 200 字"
	}
	return fields, note
}

// DefenseGroupSettings 读全部池覆盖（按池名排序）。池被停用时仍列出并标 Disabled。
func (s *Service) DefenseGroupSettings(ctx context.Context) ([]DefenseGroupSettings, error) {
	rows, err := s.repo.ListDefenseGroupSettings(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := s.withPools(ctx, rows)
	if err != nil {
		return nil, err
	}
	out := make([]DefenseGroupSettings, 0, len(groups))
	for _, g := range groups {
		out = append(out, groupFromRow(g.DefenseGroupSettingsRow, g.pool))
	}
	return out, nil
}

// UpsertDefenseGroupSettings 新增或修改一个池的覆盖。池必须存在且未停用；取值与原因同全局开关；
// 内容没变时不推进版号、不写审计。保存、审计一个事务，提交后推进配置纪元，池里的在线节点据此换档。
func (s *Service) UpsertDefenseGroupSettings(ctx context.Context, in DefenseGroupInput) (DefenseGroupSettings, error) {
	fields, note := defenseGroupValid(in)
	if len(fields) > 0 {
		return DefenseGroupSettings{}, errs.Invalid(fields)
	}
	pools, err := s.nodes.DefensePools(ctx, []uuid.UUID{in.PoolID})
	if err != nil {
		return DefenseGroupSettings{}, err
	}
	pool, ok := pools[in.PoolID]
	if !ok || pool.Disabled {
		return DefenseGroupSettings{}, errs.Invalid(map[string]string{"pool_id": "权限组不存在或已停用"})
	}
	by := actorID(ctx)
	now := s.clock().UTC().Truncate(time.Microsecond)
	var out DefenseGroupSettings
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		cur, found, err := s.repo.GetDefenseGroupSettings(ctx, in.PoolID)
		if err != nil {
			return err
		}
		if found && cur.Mode == in.Mode && cur.Level2 == in.Level2 && cur.Level3 == in.Level3 && cur.Level4 == in.Level4 && cur.Level5 == in.Level5 {
			out = groupFromRow(cur, pool)
			return nil
		}
		row, err := s.repo.UpsertDefenseGroupSettings(ctx, repo.DefenseGroupSettingsRow{
			PoolID: in.PoolID, Mode: in.Mode, Level2: in.Level2, Level3: in.Level3, Level4: in.Level4, Level5: in.Level5, Note: note,
		}, by, now)
		if err != nil {
			return err
		}
		if err := s.repo.BumpDefenseGroupRevision(ctx); err != nil {
			return err
		}
		out = groupFromRow(row, pool)
		s.nodes.MarkConfigChanged(ctx)
		from := map[string]any(nil)
		if found {
			from = map[string]any{"mode": cur.Mode, "level2": cur.Level2, "level3": cur.Level3, "level4": cur.Level4, "level5": cur.Level5}
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefenseGroupSettingsUpdate, ResourceType: "node_defense_group",
			Data: map[string]any{
				"pool_id":  in.PoolID,
				"revision": row.Revision,
				"reason":   note,
				"from":     from,
				"to":       map[string]any{"mode": row.Mode, "level2": row.Level2, "level3": row.Level3, "level4": row.Level4, "level5": row.Level5},
				"created":  !found,
			},
		})
	})
	if err != nil {
		return DefenseGroupSettings{}, err
	}
	return out, nil
}

// DeleteDefenseGroupSettings 撤掉一个池的覆盖：池里的节点回到全局开关。没写过覆盖时 404。
func (s *Service) DeleteDefenseGroupSettings(ctx context.Context, poolID uuid.UUID, note string) error {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > defenseRuleNoteMax {
		return errs.Invalid(map[string]string{"note": "原因最多 200 字"})
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		cur, found, err := s.repo.GetDefenseGroupSettings(ctx, poolID)
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		gone, err := s.repo.DeleteDefenseGroupSettings(ctx, poolID)
		if err != nil {
			return err
		}
		if !gone {
			return errs.New(errs.NotFound)
		}
		if err := s.repo.BumpDefenseGroupRevision(ctx); err != nil {
			return err
		}
		s.nodes.MarkConfigChanged(ctx)
		return s.audit.Write(ctx, auditsvc.Event{
			Action: ActionDefenseGroupSettingsDelete, ResourceType: "node_defense_group",
			Data: map[string]any{
				"pool_id": poolID,
				"reason":  note,
				"from":    map[string]any{"mode": cur.Mode, "level2": cur.Level2, "level3": cur.Level3, "level4": cur.Level4, "level5": cur.Level5},
			},
		})
	})
}

// groupFromRow 补上池名与停用标记（池的事实由 node 给），转成对外的形状。
func groupFromRow(r repo.DefenseGroupSettingsRow, pool DefensePool) DefenseGroupSettings {
	return DefenseGroupSettings{
		PoolID: r.PoolID, PoolName: pool.Name, Mode: r.Mode, Level2: r.Level2, Level3: r.Level3, Level4: r.Level4, Level5: r.Level5,
		Revision: r.Revision, Note: r.Note, UpdatedAt: r.UpdatedAt.UTC(), UpdatedBy: r.UpdatedBy, Disabled: pool.Disabled,
	}
}

// EffectiveDefenseSettings 返回这些服务器各自的有效开关（全局与所在各池覆盖取最保守的一档）。
// 用于总览页的「期望 vs 实际」：节点回报的 applied_revision 应等于这里的 Revision。
func (s *Service) EffectiveDefenseSettings(ctx context.Context, serverIDs []uuid.UUID) (map[uuid.UUID]DefenseSettings, error) {
	rows, err := s.effectiveDefense(ctx, serverIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]DefenseSettings, len(rows))
	for id, r := range rows {
		out[id] = DefenseSettings{Mode: r.Mode, Level2: r.Level2, Level3: r.Level3, Level4: r.Level4, Level5: r.Level5, Revision: r.PushRevision}
	}
	return out, nil
}

// DefenseSettingsFor 实现 session_defense.go 的 DefenseSettingsForBackend：这台服务器的有效开关（全局与各池覆盖取最保守的一档）。
// 读不到这台服务器时返回 NotFound，会话层会记日志并在下一轮重试，不会拿一个错档位下发。
func (s *Service) DefenseSettingsFor(ctx context.Context, serverID uuid.UUID) (DefenseSettings, error) {
	m, err := s.effectiveDefense(ctx, []uuid.UUID{serverID})
	if err != nil {
		return DefenseSettings{}, err
	}
	row, ok := m[serverID]
	if !ok {
		return DefenseSettings{}, errs.New(errs.NotFound)
	}
	return DefenseSettings{
		Mode: row.Mode, Level2: row.Level2, Level3: row.Level3, Level4: row.Level4, Level5: row.Level5, Revision: row.PushRevision,
	}, nil
}
