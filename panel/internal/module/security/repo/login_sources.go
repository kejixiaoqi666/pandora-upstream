package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// 账号登录与注册来源（guard_login_sources）：只存来源的归类结果，不存 IP。

// LoginSource 是 guard_login_sources 的一行。
type LoginSource struct {
	UserID     uuid.UUID `gorm:"column:user_id"`
	ASN        int64     `gorm:"column:asn"`
	Country    string    `gorm:"column:country"`
	Kind       string    `gorm:"column:kind"`
	Domestic   bool      `gorm:"column:domestic"`
	Registered bool      `gorm:"column:registered"`
	Hits       int       `gorm:"column:hits"`
	FirstAt    time.Time `gorm:"column:first_at"`
	LastAt     time.Time `gorm:"column:last_at"`
}

// LoginKey 是一个来源的键：运营商号加国家。
type LoginKey struct {
	ASN     int64
	Country string
}

// LoginSourceKeys 取这批账号已有的来源键，服务据此限制每个账号保留的来源个数。
func (r *Repo) LoginSourceKeys(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]map[LoginKey]struct{}, error) {
	var rows []struct {
		UserID  uuid.UUID `gorm:"column:user_id"`
		ASN     int64     `gorm:"column:asn"`
		Country string    `gorm:"column:country"`
	}
	if err := r.d.Conn(ctx).Raw(`SELECT user_id, asn, country FROM guard_login_sources WHERE user_id IN ?`, userIDs).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]map[LoginKey]struct{}, len(userIDs))
	for _, x := range rows {
		m := out[x.UserID]
		if m == nil {
			m = map[LoginKey]struct{}{}
			out[x.UserID] = m
		}
		m[LoginKey{x.ASN, x.Country}] = struct{}{}
	}
	return out, nil
}

// UpsertLoginSources 累加一批来源：次数相加、首次取较早、最近取较晚，注册标记只升不降。
func (r *Repo) UpsertLoginSources(ctx context.Context, rows []LoginSource) error {
	for _, p := range rows {
		err := r.d.Conn(ctx).Exec(`
			INSERT INTO guard_login_sources AS g (user_id, asn, country, kind, domestic, registered, hits, first_at, last_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (user_id, asn, country) DO UPDATE
			   SET hits = g.hits + EXCLUDED.hits,
			       kind = EXCLUDED.kind,
			       domestic = EXCLUDED.domestic,
			       registered = g.registered OR EXCLUDED.registered,
			       first_at = LEAST(g.first_at, EXCLUDED.first_at),
			       last_at = GREATEST(g.last_at, EXCLUDED.last_at)`,
			p.UserID, p.ASN, p.Country, p.Kind, p.Domestic, p.Registered, p.Hits, p.FirstAt, p.LastAt).Error
		if err != nil {
			return err
		}
	}
	return nil
}

// LoginSourcesSince 取最近一次出现在 since 之后的全部来源（规则作业用）。
func (r *Repo) LoginSourcesSince(ctx context.Context, since time.Time) ([]LoginSource, error) {
	var out []LoginSource
	err := r.d.Conn(ctx).Raw(`SELECT user_id, asn, country, kind, domestic, registered, hits, first_at, last_at
		FROM guard_login_sources WHERE last_at >= ?`, since).Scan(&out).Error
	return out, err
}

// LoginSourcesOf 取一个账号的全部来源，最近的在前（画像用）。
func (r *Repo) LoginSourcesOf(ctx context.Context, userID uuid.UUID) ([]LoginSource, error) {
	var out []LoginSource
	err := r.d.Conn(ctx).Raw(`SELECT user_id, asn, country, kind, domestic, registered, hits, first_at, last_at
		FROM guard_login_sources WHERE user_id = ? ORDER BY last_at DESC, asn`, userID).Scan(&out).Error
	return out, err
}

// PurgeLoginSources 删最近出现早于 before 的来源。
func (r *Repo) PurgeLoginSources(ctx context.Context, before time.Time) (int64, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM guard_login_sources WHERE last_at < ?`, before)
	return res.RowsAffected, res.Error
}
