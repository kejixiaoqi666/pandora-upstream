package repo

// 分流规则审计（迁移 00178 建表，00208 加守卫与清理函数）：审计名登记、上报去重、按日命中汇总。只有编号与次数，没有访问目标。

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

// AuditDayRead 是某天某审计名的命中次数（跨服务器、跨订阅相加）。
type AuditDayRead struct {
	Day  time.Time `gorm:"column:day"`
	Name string    `gorm:"column:name"`
	Hits int64     `gorm:"column:hits"`
}

// AuditSummaryRead 是汇总的一行：审计名、它的总命中与涉及订阅数（同一审计名的各行相同），加上它命中最多的订阅之一。
type AuditSummaryRead struct {
	AuditID int64  `gorm:"column:audit_id"`
	Name    string `gorm:"column:name"`
	Total   int64  `gorm:"column:total"`
	UIDs    int64  `gorm:"column:uids"`
	NodeUID int64  `gorm:"column:node_uid"`
	Hits    int64  `gorm:"column:hits"`
}

// InsertAuditReport 登记一份上报；同一服务器同一 report_id 已登记过返回 false（节点重发），调用方不再计数。
func (r *Repo) InsertAuditReport(ctx context.Context, serverID uuid.UUID, reportID string, hits int, received time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO audit_reports (server_id, report_id, hits, received_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (server_id, report_id) DO NOTHING`,
		serverID, reportID, hits, received)
	return res.RowsAffected == 1, res.Error
}

// UpsertAuditDaily 把命中累加进 day（UTC 日期）的汇总；登记表里没有的审计编号（节点拿着旧配置或伪造）由 JOIN 滤掉。
func (r *Repo) UpsertAuditDaily(ctx context.Context, serverID uuid.UUID, day string, rows []AuditRow) error {
	if len(rows) == 0 {
		return nil
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return r.d.Conn(ctx).Exec(`
		INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits)
		SELECT c.node_uid, ?::date, n.id, ?::uuid, c.hits
		  FROM jsonb_to_recordset(?::jsonb) AS c(node_uid bigint, audit_id bigint, hits bigint)
		  JOIN audit_names n ON n.id = c.audit_id
		ON CONFLICT (node_uid, day, audit_id, server_id) DO UPDATE SET hits = audit_daily.hits + EXCLUDED.hits`,
		day, serverID, string(raw)).Error
}

// EnsureAuditNames 登记还没有的审计名（不分大小写；已有的保留原写法与编号），返回这些名字的登记。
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

// AuditDaysForUIDs 读这些订阅在 [from, to] 每天每个审计名的命中（跨服务器、跨订阅相加），日期新到旧、名字排序。
func (r *Repo) AuditDaysForUIDs(ctx context.Context, uids []int64, from, to string) ([]AuditDayRead, error) {
	var out []AuditDayRead
	err := r.d.Conn(ctx).Raw(`
		SELECT d.day, n.name, sum(d.hits)::bigint AS hits
		  FROM audit_daily d JOIN audit_names n ON n.id = d.audit_id
		 WHERE d.node_uid IN ? AND d.day BETWEEN ?::date AND ?::date
		 GROUP BY d.day, n.id, n.name
		 ORDER BY d.day DESC, n.name`, uids, from, to).Scan(&out).Error
	return out, err
}

// AuditSummary 读 [from, to] 每个审计名的总命中、涉及订阅数与命中最多的 limit 个订阅：先按 (审计名, 订阅) 分组一次，
// 总数、订阅数、排名都从这一份分组结果上用窗口函数算（不另做 count(DISTINCT)，90 天的量不在磁盘上外排）。
// 每个审计名至少一行（有命中才有分组），按总命中多的在前、同名内按命中多的在前。
func (r *Repo) AuditSummary(ctx context.Context, from, to string, limit int) ([]AuditSummaryRead, error) {
	var out []AuditSummaryRead
	err := r.d.Conn(ctx).Raw(`
		WITH g AS (
		  SELECT audit_id, node_uid, sum(hits)::bigint AS hits
		    FROM audit_daily
		   WHERE day BETWEEN ?::date AND ?::date
		   GROUP BY audit_id, node_uid
		), r AS (
		  SELECT audit_id, node_uid, hits,
		         sum(hits) OVER (PARTITION BY audit_id)::bigint AS total,
		         count(*) OVER (PARTITION BY audit_id) AS uids,
		         row_number() OVER (PARTITION BY audit_id ORDER BY hits DESC, node_uid) AS rn
		    FROM g
		)
		SELECT r.audit_id, n.name, r.total, r.uids, r.node_uid, r.hits
		  FROM r JOIN audit_names n ON n.id = r.audit_id
		 WHERE r.rn <= ?
		 ORDER BY r.total DESC, n.name, r.audit_id, r.hits DESC, r.node_uid`, from, to, limit).Scan(&out).Error
	return out, err
}

// PurgeAuditReports 调库函数 purge_audit_reports(before, limit)（只追加表，迁移 00208），返回删除行数。
func (r *Repo) PurgeAuditReports(ctx context.Context, before time.Time, batch int) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw("SELECT purge_audit_reports(?, ?)", before, batch).Scan(&n).Error
	return n, err
}

// PurgeAuditDaily 调库函数 purge_audit_daily(before, limit)（禁删表，迁移 00208），删日期早于 before 所在 UTC 日的一批。
func (r *Repo) PurgeAuditDaily(ctx context.Context, before time.Time, batch int) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw("SELECT purge_audit_daily(?, ?)", before, batch).Scan(&n).Error
	return n, err
}
