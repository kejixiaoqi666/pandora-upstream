package repo

// 分流规则审计（迁移 00178）：审计名登记、上报去重、按日命中汇总。只有编号与次数，没有访问目标。

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// AuditRow 是写入审计日汇总的一行（调用方已按 (node_uid, audit_id) 合并）。
type AuditRow struct {
	NodeUID int64 `json:"node_uid"`
	AuditID int64 `json:"audit_id"`
	Hits    int64 `json:"hits"`
}

// AuditName 是一条审计名登记。
type AuditName struct {
	ID   int64  `gorm:"column:id"`
	Name string `gorm:"column:name"`
}

// AuditDayRead 是某天某审计名的命中次数（跨服务器相加）。
type AuditDayRead struct {
	Day     time.Time `gorm:"column:day"`
	AuditID int64     `gorm:"column:audit_id"`
	Name    string    `gorm:"column:name"`
	Hits    int64     `gorm:"column:hits"`
}

// AuditRuleRead 是一个审计名在一段日子里的总命中与涉及的订阅数。
type AuditRuleRead struct {
	AuditID int64  `gorm:"column:audit_id"`
	Name    string `gorm:"column:name"`
	Hits    int64  `gorm:"column:hits"`
	UIDs    int64  `gorm:"column:uids"`
}

// AuditTopRead 是某审计名下命中最多的订阅。
type AuditTopRead struct {
	AuditID int64 `gorm:"column:audit_id"`
	NodeUID int64 `gorm:"column:node_uid"`
	Hits    int64 `gorm:"column:hits"`
}

// InsertAuditReport 登记一份上报；同一服务器同一 report_id 已登记过返回 false（节点重发），调用方不再计数。
func (r *Repo) InsertAuditReport(ctx context.Context, serverID uuid.UUID, reportID string, hits int, received time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO audit_reports (server_id, report_id, hits, received_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (server_id, report_id) DO NOTHING`,
		serverID, reportID, hits, received)
	return res.RowsAffected == 1, res.Error
}

// UpsertAuditDaily 把命中累加进 day 的汇总；登记表里没有的审计编号（节点拿着已删的旧配置）由 JOIN 滤掉，返回实际写入行数。
func (r *Repo) UpsertAuditDaily(ctx context.Context, serverID uuid.UUID, day string, rows []AuditRow) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return 0, err
	}
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits)
		SELECT c.node_uid, ?::date, n.id, ?::uuid, c.hits
		  FROM jsonb_to_recordset(?::jsonb) AS c(node_uid bigint, audit_id bigint, hits bigint)
		  JOIN audit_names n ON n.id = c.audit_id
		ON CONFLICT (node_uid, day, audit_id, server_id) DO UPDATE SET hits = audit_daily.hits + EXCLUDED.hits`,
		day, serverID, string(raw))
	return res.RowsAffected, res.Error
}

// EnsureAuditNames 登记还没有的审计名（不分大小写），返回全部名字的登记；已有的保留原写法。
func (r *Repo) EnsureAuditNames(ctx context.Context, names []string) ([]AuditName, error) {
	if len(names) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(names)
	if err != nil {
		return nil, err
	}
	if err := r.d.Conn(ctx).Exec(`
		INSERT INTO audit_names (name)
		SELECT n FROM jsonb_array_elements_text(?::jsonb) AS t(n)
		 WHERE NOT EXISTS (SELECT 1 FROM audit_names a WHERE lower(a.name) = lower(t.n))
		ON CONFLICT ((lower(name))) DO NOTHING`, string(raw)).Error; err != nil {
		return nil, err
	}
	var out []AuditName
	err = r.d.Conn(ctx).Raw(`
		SELECT id, name FROM audit_names
		 WHERE lower(name) IN (SELECT lower(n) FROM jsonb_array_elements_text(?::jsonb) AS t(n))`, string(raw)).Scan(&out).Error
	return out, err
}

// AuditNamesByID 按编号取审计名。
func (r *Repo) AuditNamesByID(ctx context.Context, ids []int64) ([]AuditName, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []AuditName
	err := r.d.Conn(ctx).Raw(`SELECT id, name FROM audit_names WHERE id IN ?`, ids).Scan(&out).Error
	return out, err
}

// AuditDaysForUIDs 读这些订阅在 [from, to] 每天每个审计名的命中（跨服务器、跨订阅相加），按日期新到旧、名字排序。
func (r *Repo) AuditDaysForUIDs(ctx context.Context, uids []int64, from, to string) ([]AuditDayRead, error) {
	var out []AuditDayRead
	err := r.d.Conn(ctx).Raw(`
		SELECT d.day, d.audit_id, n.name, sum(d.hits)::bigint AS hits
		  FROM audit_daily d JOIN audit_names n ON n.id = d.audit_id
		 WHERE d.node_uid IN ? AND d.day BETWEEN ?::date AND ?::date
		 GROUP BY d.day, d.audit_id, n.name
		 ORDER BY d.day DESC, n.name`, uids, from, to).Scan(&out).Error
	return out, err
}

// AuditRules 读 [from, to] 每个审计名的总命中与涉及订阅数，命中多的在前。
func (r *Repo) AuditRules(ctx context.Context, from, to string) ([]AuditRuleRead, error) {
	var out []AuditRuleRead
	err := r.d.Conn(ctx).Raw(`
		SELECT d.audit_id, n.name, sum(d.hits)::bigint AS hits, count(DISTINCT d.node_uid) AS uids
		  FROM audit_daily d JOIN audit_names n ON n.id = d.audit_id
		 WHERE d.day BETWEEN ?::date AND ?::date
		 GROUP BY d.audit_id, n.name
		 ORDER BY hits DESC, n.name`, from, to).Scan(&out).Error
	return out, err
}

// AuditTop 读 [from, to] 每个审计名下命中最多的 limit 个订阅。
func (r *Repo) AuditTop(ctx context.Context, from, to string, limit int) ([]AuditTopRead, error) {
	var out []AuditTopRead
	err := r.d.Conn(ctx).Raw(`
		SELECT audit_id, node_uid, hits FROM (
		  SELECT audit_id, node_uid, sum(hits)::bigint AS hits,
		         row_number() OVER (PARTITION BY audit_id ORDER BY sum(hits) DESC, node_uid) AS rn
		    FROM audit_daily
		   WHERE day BETWEEN ?::date AND ?::date
		   GROUP BY audit_id, node_uid
		) t WHERE rn <= ?
		 ORDER BY audit_id, hits DESC, node_uid`, from, to, limit).Scan(&out).Error
	return out, err
}

// PurgeAuditReports 删上报登记里收到时间早于 before 的一批，返回删除行数。
func (r *Repo) PurgeAuditReports(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM audit_reports
		 WHERE ctid = ANY (ARRAY(SELECT ctid FROM audit_reports WHERE received_at < ? ORDER BY received_at LIMIT ?))`,
		before, batch)
	return res.RowsAffected, res.Error
}

// PurgeAuditDaily 删审计日汇总里日期早于 before 那一天的一批，返回删除行数。
func (r *Repo) PurgeAuditDaily(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM audit_daily
		 WHERE ctid = ANY (ARRAY(SELECT ctid FROM audit_daily WHERE day < ?::date ORDER BY day LIMIT ?))`,
		before.UTC().Format(dayLayout), batch)
	return res.RowsAffected, res.Error
}
