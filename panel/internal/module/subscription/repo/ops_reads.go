package repo

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
)

// uuidArray 把 uuid 切片编成 PostgreSQL uuid 数组字面量。
func uuidArray(ids []uuid.UUID) string {
	if len(ids) == 0 {
		return "{}"
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, id := range ids {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(id.String())
	}
	b.WriteByte('}')
	return b.String()
}

// NodeUIDsByUser 是用户全部订阅的 node_uid 与宽限用过的 grace_node_uid（含已结束的），升序去重。
func (r *Repo) NodeUIDsByUser(ctx context.Context, userID uuid.UUID) ([]int64, error) {
	out := []int64{}
	err := r.d.Conn(ctx).Raw(`
		SELECT node_uid FROM subscriptions WHERE user_id = ?
		UNION
		SELECT g.grace_node_uid FROM subscription_proxy_graces g JOIN subscriptions s ON s.id = g.subscription_id WHERE s.user_id = ?
		ORDER BY 1`, userID, userID).Scan(&out).Error
	return out, mapErr(err)
}

// liveCond 是「生效订阅」的 SQL 片段；? 占位为 now（timestamptz）。
const liveCond = `(s.status = 'active' AND s.current_period_end > CAST(? AS timestamptz) AND s.renewal_closed_at IS NULL)`

// OpsMatch 是按「当前订阅」行筛用户的条件。
type OpsMatch struct {
	Now         time.Time
	RequireLive *bool
	PlanID      *uuid.UUID
	// EndFrom / EndTo 限定当前订阅的到期时间区间 [EndFrom, EndTo)，哪端为 nil 就不限那端
	EndFrom *time.Time
	EndTo   *time.Time
}

// OpsCurrentRow 是一个用户的当前订阅摘要（repo 层）。
type OpsCurrentRow struct {
	UserID    uuid.UUID `gorm:"column:user_id"`
	PlanID    uuid.UUID `gorm:"column:plan_id"`
	PeriodEnd time.Time `gorm:"column:period_end"`
	Permanent bool      `gorm:"column:permanent"`
	Live      bool      `gorm:"column:live"`
	LiveCount int       `gorm:"column:live_count"`
}

// OpsFetchFilter 是访问明细里订阅拉取的筛选。
type OpsFetchFilter struct {
	IPHash      []byte
	FilterUsers bool
	UserIDs     []uuid.UUID
	Outcome     string
	Limit       int
}

// OpsFetchRow 是一次订阅拉取（repo 层）。
type OpsFetchRow struct {
	UserID    *uuid.UUID `gorm:"column:user_id"`
	RequestID *string    `gorm:"column:request_id"`
	IPEnc     []byte     `gorm:"column:ip_enc"`
	UAEnc     []byte     `gorm:"column:ua_enc"`
	UAFamily  string     `gorm:"column:ua_family"`
	Result    string     `gorm:"column:result"`
	Format    string     `gorm:"column:format"`
	FetchedAt time.Time  `gorm:"column:fetched_at"`
	Ops       bool       `gorm:"column:ops"`
	// 只有 OpsUserFetchPage 填：库里失败的拉取也记 0，这里只在有意义时给（线路数只有成功的有，字节数成功与过期提示有），其余为 NULL
	NodeCount   *int   `gorm:"column:node_count"`
	BytesSent   *int64 `gorm:"column:bytes_sent"`
	TokenPrefix string `gorm:"column:token_prefix"`
}

// OpsUsersWithAny 返回至少有过一份订阅的用户 id（升序）。
func (r *Repo) OpsUsersWithAny(ctx context.Context) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.d.Conn(ctx).Raw(`SELECT DISTINCT user_id FROM subscriptions ORDER BY user_id`).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []uuid.UUID{}, nil
	}
	return out, nil
}

// OpsMatchUsers 按当前订阅行与可选条件筛用户 id（升序）。
func (r *Repo) OpsMatchUsers(ctx context.Context, m OpsMatch) ([]uuid.UUID, error) {
	q := `
		WITH cur AS (
		  SELECT DISTINCT ON (s.user_id) s.user_id, s.plan_id, s.current_period_end,
		         bool_or(` + liveCond + `) OVER (PARTITION BY s.user_id) AS has_live
		    FROM subscriptions s
		   ORDER BY s.user_id, (` + liveCond + `) DESC, s.current_period_end DESC, s.created_at DESC, s.id DESC)
		SELECT user_id FROM cur WHERE true`
	// liveCond 在上面出现两次（bool_or 与 ORDER BY），各占一个 now
	args := []any{m.Now, m.Now}
	if m.RequireLive != nil {
		q += ` AND has_live = ?`
		args = append(args, *m.RequireLive)
	}
	if m.PlanID != nil {
		q += ` AND plan_id = ?`
		args = append(args, *m.PlanID)
	}
	if m.EndFrom != nil {
		q += ` AND current_period_end >= ?`
		args = append(args, *m.EndFrom)
	}
	if m.EndTo != nil {
		q += ` AND current_period_end < ?`
		args = append(args, *m.EndTo)
	}
	q += ` ORDER BY user_id`

	var out []uuid.UUID
	err := r.d.Conn(ctx).Raw(q, args...).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []uuid.UUID{}, nil
	}
	return out, nil
}

// OpsCurrentByUsers 批量取用户的当前订阅行。
func (r *Repo) OpsCurrentByUsers(ctx context.Context, userIDs []uuid.UUID, now time.Time) ([]OpsCurrentRow, error) {
	if len(userIDs) == 0 {
		return []OpsCurrentRow{}, nil
	}
	var out []OpsCurrentRow
	err := r.d.Conn(ctx).Raw(`
		SELECT DISTINCT ON (s.user_id) s.user_id, s.plan_id, s.current_period_end AS period_end, s.permanent, (`+liveCond+`) AS live,
		       (count(*) FILTER (WHERE `+liveCond+`) OVER (PARTITION BY s.user_id))::int AS live_count
		  FROM subscriptions s
		 WHERE s.user_id = ANY(CAST(? AS uuid[]))
		 ORDER BY s.user_id, (`+liveCond+`) DESC, s.current_period_end DESC, s.created_at DESC, s.id DESC`,
		now, now, uuidArray(userIDs), now).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []OpsCurrentRow{}, nil
	}
	return out, nil
}

// OpsFetches 按条件列订阅拉取日志（时间倒序）。
func (r *Repo) OpsFetches(ctx context.Context, f OpsFetchFilter) ([]OpsFetchRow, error) {
	if f.FilterUsers && len(f.UserIDs) == 0 {
		return []OpsFetchRow{}, nil
	}
	q := `
		SELECT s.user_id, f.request_id, f.ip_enc, f.ua_enc, f.ua_family, f.result,
		       COALESCE(f.format, '') AS format, f.fetched_at, f.ops
		  FROM subscription_fetch_log f
		  LEFT JOIN subscriptions s ON s.id = f.subscription_id
		 WHERE true`
	args := []any{}
	if len(f.IPHash) > 0 {
		q += ` AND f.ip_hash = ?`
		args = append(args, f.IPHash)
	}
	if f.FilterUsers {
		q += ` AND s.user_id = ANY(CAST(? AS uuid[]))`
		args = append(args, uuidArray(f.UserIDs))
	}
	switch f.Outcome {
	case "success":
		q += ` AND f.result = 'ok'`
	case "error":
		q += ` AND f.result <> 'ok'`
	}
	q += ` ORDER BY f.fetched_at DESC, f.id DESC LIMIT ?`
	args = append(args, f.Limit)

	var out []OpsFetchRow
	err := r.d.Conn(ctx).Raw(q, args...).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []OpsFetchRow{}, nil
	}
	return out, nil
}

// OpsUserFetches 列某用户经凭据关联的拉取日志（时间倒序）。
func (r *Repo) OpsUserFetches(ctx context.Context, userID uuid.UUID, limit int) ([]OpsFetchRow, error) {
	var out []OpsFetchRow
	err := r.d.Conn(ctx).Raw(`
		SELECT c.user_id, f.request_id, f.ip_enc, f.ua_enc, f.ua_family, f.result,
		       COALESCE(f.format, '') AS format, f.fetched_at, f.ops
		  FROM subscription_fetch_log f
		  JOIN subscription_credentials c ON c.id = f.credential_id
		 WHERE c.user_id = ?
		 ORDER BY f.fetched_at DESC, f.id DESC LIMIT ?`, userID, limit).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []OpsFetchRow{}, nil
	}
	return out, nil
}

// OpsUserFetchPage 列某用户经凭据关联、拉取时间在 [from, to) 内的拉取日志（时间倒序翻页）与总条数。
func (r *Repo) OpsUserFetchPage(ctx context.Context, userID uuid.UUID, from, to time.Time, limit, offset int) ([]OpsFetchRow, int64, error) {
	var total int64
	err := r.d.Conn(ctx).Raw(`
		SELECT count(*)
		  FROM subscription_fetch_log f
		  JOIN subscription_credentials c ON c.id = f.credential_id
		 WHERE c.user_id = ? AND f.fetched_at >= ? AND f.fetched_at < ?`, userID, from, to).Scan(&total).Error
	if err != nil {
		return nil, 0, mapErr(err)
	}
	out := []OpsFetchRow{}
	if total == 0 || offset >= int(total) {
		return out, total, nil
	}
	err = r.d.Conn(ctx).Raw(`
		SELECT c.user_id, f.request_id, f.ip_enc, f.ua_enc, f.ua_family, f.result,
		       COALESCE(f.format, '') AS format, f.fetched_at, f.ops,
		       CASE WHEN f.result = 'ok' THEN f.node_count END AS node_count,
		       CASE WHEN f.result IN ('ok', 'expired') THEN f.bytes_sent END AS bytes_sent,
		       COALESCE(c.token_prefix, '') AS token_prefix
		  FROM subscription_fetch_log f
		  JOIN subscription_credentials c ON c.id = f.credential_id
		 WHERE c.user_id = ? AND f.fetched_at >= ? AND f.fetched_at < ?
		 ORDER BY f.fetched_at DESC, f.id DESC LIMIT ? OFFSET ?`, userID, from, to, limit, offset).Scan(&out).Error
	if err != nil {
		return nil, 0, mapErr(err)
	}
	return out, total, nil
}

// OpsFetchSources 统计用户自 since 以来成功拉取的不同来源 IP 数。
func (r *Repo) OpsFetchSources(ctx context.Context, userID uuid.UUID, since time.Time) (int, error) {
	var n int
	err := r.d.Conn(ctx).Raw(`
		SELECT count(DISTINCT f.ip_hash)::int
		  FROM subscription_fetch_log f
		  JOIN subscription_credentials c ON c.id = f.credential_id
		 WHERE c.user_id = ? AND f.result = 'ok' AND f.fetched_at > ? AND NOT f.ops`, userID, since).Scan(&n).Error
	if err != nil {
		return 0, mapErr(err)
	}
	return n, nil
}
