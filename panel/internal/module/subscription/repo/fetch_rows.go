package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// 本文件是防御中心读拉取日志的两条窄 SQL（由 subscription/service/fetch_rows.go 调）：
// 逐行（配置模拟和行为规则用）与按天汇总（长期留存的每日拉取次数用）。

// FetchRowRec 是一条拉取日志加上它所属的用户（没认证成功的失败行没有用户）。
type FetchRowRec struct {
	At        time.Time  `gorm:"column:at"`
	RequestID *string    `gorm:"column:request_id"`
	IPEnc     []byte     `gorm:"column:ip_enc"`
	UAEnc     []byte     `gorm:"column:ua_enc"`
	UAFamily  string     `gorm:"column:ua_family"`
	Result    string     `gorm:"column:result"`
	UserID    *uuid.UUID `gorm:"column:user_id"`
	// 只有 FetchRows 填：这行属于哪份订阅、是不是分销订阅（行为判定把分销订阅按订阅单独算）
	SubscriptionID *uuid.UUID `gorm:"column:subscription_id"`
	Reseller       bool       `gorm:"column:reseller"`
}

// FetchRows 取 since 之后最近的 limit 行（时间从新到旧）。
func (r *Repo) FetchRows(ctx context.Context, since time.Time, limit int) ([]FetchRowRec, error) {
	var rows []FetchRowRec
	err := r.d.Conn(ctx).Raw(`
SELECT f.fetched_at AS at, f.request_id, f.ip_enc, f.ua_enc, f.ua_family, f.result, c.user_id,
       f.subscription_id, COALESCE(s.reseller, false) AS reseller
  FROM subscription_fetch_log f
  LEFT JOIN subscription_credentials c ON c.id = f.credential_id
  LEFT JOIN subscriptions s ON s.id = c.subscription_id
 WHERE f.fetched_at > ? AND NOT f.ops
 ORDER BY f.fetched_at DESC
 LIMIT ?`, since, limit).Scan(&rows).Error
	return rows, mapErr(err)
}

// RequestFetchRec 是管理员精确查询的白名单投影，不读原始 IP、UA、哈希或令牌。
type RequestFetchRec struct {
	ID                                   uuid.UUID
	At                                   time.Time
	UserID, SubscriptionID, CredentialID *uuid.UUID
	UAFamily, Result                     string
	Format                               *string
	Ops                                  bool
}

// FetchByRequestID 列出同一全号的独立拉取，包含运维行；未识别凭据的失败不借用别的行认人。
func (r *Repo) FetchByRequestID(ctx context.Context, id string, limit int) ([]RequestFetchRec, error) {
	var rows []RequestFetchRec
	err := r.d.Conn(ctx).Raw(`
SELECT f.id, f.fetched_at AS at, c.user_id, f.subscription_id, f.credential_id,
       f.ua_family, f.result, f.format, f.ops
  FROM subscription_fetch_log f
  LEFT JOIN subscription_credentials c ON c.id = f.credential_id
 WHERE f.request_id = ?
 ORDER BY f.fetched_at DESC, f.id
 LIMIT ?`, id, limit).Scan(&rows).Error
	return rows, mapErr(err)
}

// FetchDailyRec 是一个用户一天（北京时间）的拉取汇总。
type FetchDailyRec struct {
	UserID   uuid.UUID `gorm:"column:user_id"`
	Day      time.Time `gorm:"column:day"`
	Pulls    int       `gorm:"column:pulls"`
	Failures int       `gorm:"column:failures"`
	IPs      int       `gorm:"column:ips"`
}

// FetchDaily 汇总 [from, to) 内已认证的拉取：成功与过期算「拉取」，其余算「失败」。
func (r *Repo) FetchDaily(ctx context.Context, from, to time.Time) ([]FetchDailyRec, error) {
	var rows []FetchDailyRec
	err := r.d.Conn(ctx).Raw(`
SELECT c.user_id,
       (f.fetched_at AT TIME ZONE 'Asia/Shanghai')::date AS day,
       (count(*) FILTER (WHERE f.result IN ('ok', 'expired')))::int AS pulls,
       (count(*) FILTER (WHERE f.result NOT IN ('ok', 'expired')))::int AS failures,
       count(DISTINCT f.ip_hash)::int AS ips
  FROM subscription_fetch_log f
  JOIN subscription_credentials c ON c.id = f.credential_id
 WHERE f.fetched_at >= ? AND f.fetched_at < ? AND NOT f.ops
 GROUP BY c.user_id, day`, from, to).Scan(&rows).Error
	return rows, mapErr(err)
}

// AccountFactRec 是一个用户的订阅事实：最早开通时间、是否有生效的订阅、usedSince 以来的流量。
type AccountFactRec struct {
	UserID  uuid.UUID `gorm:"column:user_id"`
	Created time.Time `gorm:"column:created_at"`
	Active  bool      `gorm:"column:active"`
	Used    int64     `gorm:"column:used"`
}

// AccountFacts 读全部有订阅的用户的事实（一条 SQL）。
func (r *Repo) AccountFacts(ctx context.Context, usedSince time.Time) ([]AccountFactRec, error) {
	var rows []AccountFactRec
	err := r.d.Conn(ctx).Raw(`
WITH u AS (
  SELECT s.user_id, sum(d.bytes)::bigint AS used
    FROM subscription_usage_daily d
    JOIN subscriptions s ON s.id = d.subscription_id
   WHERE d.day >= ?::date AND NOT s.reseller
   GROUP BY s.user_id
)
SELECT s.user_id, min(s.created_at) AS created_at, bool_or(s.status = 'active') AS active, COALESCE(max(u.used), 0)::bigint AS used
  FROM subscriptions s
  LEFT JOIN u ON u.user_id = s.user_id
 WHERE NOT s.reseller
 GROUP BY s.user_id`, usedSince).Scan(&rows).Error
	return rows, mapErr(err)
}

// ResellerSubFactRec 是一份分销订阅的事实：属主（分销商）、开通时间、是否生效、usedSince 以来的流量。
type ResellerSubFactRec struct {
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	UserID         uuid.UUID `gorm:"column:user_id"`
	Created        time.Time `gorm:"column:created_at"`
	Active         bool      `gorm:"column:active"`
	Used           int64     `gorm:"column:used"`
}

// ResellerSubFacts 读全部分销订阅的事实（一条 SQL）。
func (r *Repo) ResellerSubFacts(ctx context.Context, usedSince time.Time) ([]ResellerSubFactRec, error) {
	var rows []ResellerSubFactRec
	err := r.d.Conn(ctx).Raw(`
SELECT s.id AS subscription_id, s.user_id, s.created_at, (s.status = 'active') AS active,
       COALESCE((SELECT sum(d.bytes) FROM subscription_usage_daily d WHERE d.subscription_id = s.id AND d.day >= ?::date), 0)::bigint AS used
  FROM subscriptions s
 WHERE s.reseller`, usedSince).Scan(&rows).Error
	return rows, mapErr(err)
}

// FetchRowsByIPHash 取某个来源（IP 的 HMAC，十六进制）since 之后最近的 limit 行，时间从新到旧。
func (r *Repo) FetchRowsByIPHash(ctx context.Context, ipHashHex string, since time.Time, limit int) ([]FetchRowRec, error) {
	var rows []FetchRowRec
	err := r.d.Conn(ctx).Raw(`
SELECT f.fetched_at AS at, f.request_id, f.ip_enc, f.ua_enc, f.ua_family, f.result, c.user_id
  FROM subscription_fetch_log f
  LEFT JOIN subscription_credentials c ON c.id = f.credential_id
 WHERE f.ip_hash = decode(?, 'hex') AND f.fetched_at > ? AND NOT f.ops
 ORDER BY f.fetched_at DESC
 LIMIT ?`, ipHashHex, since, limit).Scan(&rows).Error
	return rows, mapErr(err)
}

// FetchRowsByUser 取某个用户 since 之后最近的 limit 行，时间从新到旧。
func (r *Repo) FetchRowsByUser(ctx context.Context, userID uuid.UUID, since time.Time, limit int) ([]FetchRowRec, error) {
	var rows []FetchRowRec
	err := r.d.Conn(ctx).Raw(`
SELECT f.fetched_at AS at, f.request_id, f.ip_enc, f.ua_enc, f.ua_family, f.result, c.user_id
  FROM subscription_credentials c
  JOIN subscription_fetch_log f ON f.credential_id = c.id
 WHERE c.user_id = ? AND f.fetched_at > ? AND NOT f.ops
 ORDER BY f.fetched_at DESC
 LIMIT ?`, userID, since, limit).Scan(&rows).Error
	return rows, mapErr(err)
}

// LatestFetchAt 取订阅拉取日志里最近一条的时间；日志是空的返回 nil。
// 聚合总有一行，空表时是 NULL：用 Row().Scan 扫进 **time.Time（database/sql 把 NULL 置成 nil）；
// GORM 的 Scan 会先把 nil 指针分配成 time.Time 再扫，空表报 unsupported Scan。
func (r *Repo) LatestFetchAt(ctx context.Context) (*time.Time, error) {
	var at *time.Time
	if err := r.d.Conn(ctx).Raw(`SELECT max(fetched_at) FROM subscription_fetch_log`).Row().Scan(&at); err != nil {
		return nil, mapErr(err)
	}
	return at, nil
}

// FetchWindows 数 days+1 个等长时段里成功的订阅拉取（不含运维拉取）：第 k 个时段是 (end − k 天 − window, end − k 天]。
// 每个时段一次走 subscription_fetch_log_time_idx 的范围计数，只扫这几段。
func (r *Repo) FetchWindows(ctx context.Context, end time.Time, window time.Duration, days int) ([]int64, error) {
	var out []int64
	err := r.d.Conn(ctx).Raw(`
SELECT (SELECT count(*) FROM subscription_fetch_log f
         WHERE f.fetched_at >  ?::timestamptz - k * interval '1 day' - ? * interval '1 second'
           AND f.fetched_at <= ?::timestamptz - k * interval '1 day'
           AND f.result = 'ok' AND NOT f.ops)
  FROM generate_series(0, ?) AS k
 ORDER BY k`, end, window.Seconds(), end, days).Scan(&out).Error
	return out, mapErr(err)
}
