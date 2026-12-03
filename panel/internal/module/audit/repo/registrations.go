package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// RegistrationRow 是一条注册审计（本人为操作者）：来源 IP 密文，以及在这个 IP 上注册过的账号数（整个保留期内）。
type RegistrationRow struct {
	ActorID    uuid.UUID `gorm:"column:actor_id"`
	IPEnc      []byte    `gorm:"column:ip_enc"`
	OccurredAt time.Time `gorm:"column:occurred_at"`
	SameIP     int       `gorm:"column:same_ip"`
}

// Registrations 取 since 之后的注册审计，新的在前、最多 limit 条。同 IP 注册数在 CTE 里按这批 ip_hash 聚合一次，
// 不对每行跑相关子查询（共用出口 IP 的审计行很多）；两段都走 audit_events_action_idx（action, occurred_at）。
func (r *Repo) Registrations(ctx context.Context, since time.Time, limit int) ([]RegistrationRow, error) {
	var rows []RegistrationRow
	err := r.d.Conn(ctx).Raw(`
		WITH reg AS MATERIALIZED (
			SELECT actor_id, ip_hash, ip_enc, occurred_at
			  FROM audit_events
			 WHERE action = 'user.registered' AND actor_kind = 'user' AND actor_id IS NOT NULL
			   AND occurred_at > ? AND NOT ops
			 ORDER BY occurred_at DESC, id DESC
			 LIMIT ?
		), same AS (
			SELECT g.ip_hash, count(DISTINCT g.actor_id)::int AS n
			  FROM audit_events g
			 WHERE g.action = 'user.registered' AND g.actor_kind = 'user'
			   AND g.ip_hash IN (SELECT ip_hash FROM reg WHERE ip_hash IS NOT NULL) AND NOT g.ops
			 GROUP BY g.ip_hash
		)
		SELECT reg.actor_id, reg.ip_enc, reg.occurred_at, COALESCE(same.n, 0) AS same_ip
		  FROM reg LEFT JOIN same ON same.ip_hash = reg.ip_hash
		 ORDER BY reg.occurred_at DESC`, since, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return []RegistrationRow{}, nil
	}
	return rows, nil
}
