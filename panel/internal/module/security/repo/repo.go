// Package repo 是 security 模块（原 guard）唯一使用 GORM 的数据访问层。
package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// Repo 是 guard 相关表的 GORM 访问入口。
type Repo struct{ d *db.DB }

// New 构造 Repo。
func New(d *db.DB) *Repo { return &Repo{d: d} }

// RuleFilter 是名单列表的筛选；零值不参与过滤。
type RuleFilter struct {
	Kind, Action, Scope string
	Q                   string
	Limit, Offset       int
}

// AllRules 读出全部还没到期的名单（构建内存快照用）。
func (r *Repo) AllRules(ctx context.Context, now time.Time) ([]model.Rule, error) {
	var rows []model.Rule
	if err := r.d.Conn(ctx).Where("expires_at IS NULL OR expires_at > ?", now).Order("created_at, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// UpsertAutoBan 写一条自动临时封禁（IP 拦截、带到期时间）：没有就插入；已有自动封禁就把到期时间往后推；
// 已有后台手加的同一条（同类型、动作、范围、值）不动它。返回是否写了（插入或延长）。
func (r *Repo) UpsertAutoBan(ctx context.Context, row model.Rule) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`INSERT INTO guard_rules (kind, action, scope, value, note, source, expires_at)
		 VALUES ('ip', 'deny', ?, ?, ?, 'auto', ?)
		 ON CONFLICT ON CONSTRAINT guard_rules_unique DO UPDATE
		    SET expires_at = EXCLUDED.expires_at, note = EXCLUDED.note
		  WHERE guard_rules.source = 'auto' AND guard_rules.expires_at < EXCLUDED.expires_at`,
		row.Scope, row.Value, row.Note, row.ExpiresAt)
	return res.RowsAffected == 1, res.Error
}

// PurgeExpiredRules 删掉已到期的名单（自动封禁与手加的临时名单），返回删了几条。
func (r *Repo) PurgeExpiredRules(ctx context.Context, now time.Time) (int64, error) {
	res := r.d.Conn(ctx).Where("expires_at IS NOT NULL AND expires_at <= ?", now).Delete(&model.Rule{})
	return res.RowsAffected, res.Error
}

// ListRules 分页列名单，新的在前；返回满足条件的总数。
func (r *Repo) ListRules(ctx context.Context, f RuleFilter) ([]model.Rule, int64, error) {
	q := r.d.Conn(ctx).Model(&model.Rule{})
	if f.Kind != "" {
		q = q.Where("kind = ?", f.Kind)
	}
	if f.Action != "" {
		q = q.Where("action = ?", f.Action)
	}
	if f.Scope != "" {
		q = q.Where("scope = ?", f.Scope)
	}
	if f.Q != "" {
		pat := db.ContainsPattern(f.Q)
		q = q.Where("(value ILIKE ? ESCAPE '\\' OR note ILIKE ? ESCAPE '\\')", pat, pat)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.Rule
	err := q.Order("created_at DESC, id DESC").Limit(f.Limit).Offset(f.Offset).Find(&rows).Error
	return rows, total, err
}

// InsertRules 批量加名单；已存在的（同类型、动作、范围、值）跳过，返回真正新增的条数。
func (r *Repo) InsertRules(ctx context.Context, rows []model.Rule) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	res := r.d.Conn(ctx).Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&rows, 500)
	return res.RowsAffected, res.Error
}

// DeleteRule 删一条名单；返回被删的那一行，没有时 ok=false。
func (r *Repo) DeleteRule(ctx context.Context, id uuid.UUID) (model.Rule, bool, error) {
	var row model.Rule
	res := r.d.Conn(ctx).Clauses(clause.Returning{}).Where("id = ?", id).Delete(&row)
	if res.Error != nil {
		return model.Rule{}, false, res.Error
	}
	return row, res.RowsAffected == 1, nil
}

// GetSettings 读唯一一行设置。
func (r *Repo) GetSettings(ctx context.Context) (model.Settings, error) {
	var s model.Settings
	err := r.d.Conn(ctx).Where("id = 1").Take(&s).Error
	return s, err
}

// SaveSettings 写唯一一行设置。
func (r *Repo) SaveSettings(ctx context.Context, s model.Settings) error {
	res := r.d.Conn(ctx).Model(&model.Settings{}).Where("id = 1").Updates(settingsUpdates(s))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errors.New("guard: 设置行不存在")
	}
	return nil
}

// InsertEvents 批量写拦截事件。
func (r *Repo) InsertEvents(ctx context.Context, rows []model.Event) error {
	if len(rows) == 0 {
		return nil
	}
	return r.d.Conn(ctx).CreateInBatches(&rows, 500).Error
}

// AddHourly 把一批小时计数累加进汇总表（存在就加）。
func (r *Repo) AddHourly(ctx context.Context, rows []model.Hourly) error {
	if len(rows) == 0 {
		return nil
	}
	return r.d.Conn(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "hour"}, {Name: "scope"}, {Name: "verdict"}, {Name: "reason"}},
		DoUpdates: clause.Assignments(map[string]any{"n": gorm.Expr("guard_hourly.n + EXCLUDED.n")}),
	}).CreateInBatches(&rows, 500).Error
}

// EventFilter 是事件列表的筛选。
type EventFilter struct {
	Scope, Verdict, IP string
	Limit, Offset      int
}

// ListEvents 分页列事件，新的在前。
func (r *Repo) ListEvents(ctx context.Context, f EventFilter) ([]model.Event, int64, error) {
	q := r.d.Conn(ctx).Model(&model.Event{})
	if f.Scope != "" {
		q = q.Where("scope = ?", f.Scope)
	}
	if f.Verdict != "" {
		q = q.Where("verdict = ?", f.Verdict)
	}
	if f.IP != "" {
		q = q.Where("ip = ?", f.IP)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.Event
	err := q.Order("at DESC, id DESC").Limit(f.Limit).Offset(f.Offset).Find(&rows).Error
	return rows, total, err
}

// HitFilter 是访问日志「被拦截」一路的筛选：Verdicts 必填；IP 非空按来源 IP；FilterTokens 为真时只看 Tokens 这些令牌哈希
// （空就一条都没有，调用方不该来查）。
type HitFilter struct {
	Verdicts     []string
	IP           string
	FilterTokens bool
	Tokens       []string
	Limit        int
}

// HitEvents 按时间倒序取真拦下（或换了假订阅、要求先验证）的事件，一条 SQL；
// 按来源 IP 走 guard_events_ip_idx，按令牌走 guard_events_token_idx（00152），都不带时走 guard_events_at_idx。
func (r *Repo) HitEvents(ctx context.Context, f HitFilter) ([]model.Event, error) {
	q := r.d.Conn(ctx).Model(&model.Event{}).Where("verdict IN ?", f.Verdicts)
	if f.IP != "" {
		q = q.Where("ip = ?", f.IP)
	}
	if f.FilterTokens {
		q = q.Where("token_hash <> '' AND token_hash IN ?", f.Tokens)
	}
	var rows []model.Event
	err := q.Order("at DESC, id DESC").Limit(f.Limit).Find(&rows).Error
	return rows, err
}

// HourlySince 读 since 之后的小时汇总。
func (r *Repo) HourlySince(ctx context.Context, since time.Time) ([]model.Hourly, error) {
	var rows []model.Hourly
	err := r.d.Conn(ctx).Where("hour >= ?", since).Order("hour").Find(&rows).Error
	return rows, err
}

// PurgeEvents 分批删 before 之前的事件，每批最多 limit 行；返回本批删了多少。
func (r *Repo) PurgeEvents(ctx context.Context, before time.Time, limit int) (int64, error) {
	res := r.d.Conn(ctx).Exec(
		`DELETE FROM guard_events WHERE id IN (SELECT id FROM guard_events WHERE at < ? LIMIT ?)`, before, limit)
	return res.RowsAffected, res.Error
}

// PurgeHourly 删 before 之前的小时汇总。
func (r *Repo) PurgeHourly(ctx context.Context, before time.Time) (int64, error) {
	res := r.d.Conn(ctx).Where("hour < ?", before).Delete(&model.Hourly{})
	return res.RowsAffected, res.Error
}

// settingsUpdates 是设置行要写的全部列；repo_test.go 核对它覆盖了 model.Settings 的每一列，加列漏写这里会让测试失败。
func settingsUpdates(s model.Settings) map[string]any {
	return map[string]any{
		"mode":                     s.Mode,
		"sub_ip_per_minute":        s.SubIPPerMinute,
		"block_datacenter":         s.BlockDatacenter,
		"block_scanner":            s.BlockScanner,
		"score_observe":            s.ScoreObserve,
		"score_honeypot":           s.ScoreHoneypot,
		"score_block":              s.ScoreBlock,
		"site_ip_per_minute":       s.SiteIPPerMinute,
		"site_block_datacenter":    s.SiteBlockDatacenter,
		"site_block_scanner":       s.SiteBlockScanner,
		"site_challenge":           s.SiteChallenge,
		"site_require_ipv4":        s.SiteRequireIPv4,
		"sub_enum_limit":           s.SubEnumLimit,
		"sub_watermark":            s.SubWatermark,
		"insider_group_sni":        s.InsiderGroupSNI,
		"alert_hits_per_hour":      s.AlertHitsPerHour,
		"alert_leak_ips":           s.AlertLeakIPs,
		"sub_daily_pull_limit":     s.SubDailyPullLimit,
		"auto_ban":                 s.AutoBan,
		"auto_ban_hits":            s.AutoBanHits,
		"auto_ban_minutes":         s.AutoBanMinutes,
		"block_report":             s.BlockReport,
		"couse_disconnect":         s.CouseDisconnect,
		"couse_disconnect_minutes": s.CouseDisconnectMinutes,
		"updated_by":               s.UpdatedBy,
		"updated_at":               time.Now(),
	}
}

// ListEventsByTokenPrefix 按令牌哈希前缀（小写十六进制，调用方已校验）找事件，新的在前。
// 写成范围而不是 LIKE：库的排序规则不是 C 时，LIKE 'x%' 用不上 guard_events_token_idx，要扫整张表；
// 十六进制串里 g 排在所有合法字符之后，[前缀, 前缀+"g") 正好是这个前缀下的全部哈希。
func (r *Repo) ListEventsByTokenPrefix(ctx context.Context, prefix string, limit int) ([]model.Event, int64, error) {
	var rows []model.Event
	err := r.d.Conn(ctx).Where("token_hash <> '' AND token_hash >= ? AND token_hash < ?", prefix, prefix+"g").
		Order("at DESC, id DESC").Limit(limit).Find(&rows).Error
	return rows, int64(len(rows)), err
}

// PurgePullDaily 删一批 day 早于 before 的每天拉取汇总（最多 limit 行）。
func (r *Repo) PurgePullDaily(ctx context.Context, before time.Time, limit int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM guard_pull_daily p
		 USING (SELECT user_id, day FROM guard_pull_daily WHERE day < ?::date ORDER BY day LIMIT ?) x
		 WHERE p.user_id = x.user_id AND p.day = x.day`,
		before.UTC().Format(time.DateOnly), limit)
	return res.RowsAffected, res.Error
}

// PurgeGatewayHistory 调库函数 purge_guard_gateway_history(before, limit)（只追加表，迁移 00200），返回删除行数。
func (r *Repo) PurgeGatewayHistory(ctx context.Context, before time.Time, limit int) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw("SELECT purge_guard_gateway_history(?, ?)", before, limit).Scan(&n).Error
	return n, err
}
