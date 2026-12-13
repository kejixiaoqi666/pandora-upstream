package repo

import (
	"context"
	"github.com/google/uuid"
	"time"
)

type DigestHead struct {
	Version            uuid.UUID
	DeviceLimit        *int
	FirstUse, LastPull *time.Time
}
type DigestDay struct {
	Day         string
	N           int
	First, Last time.Time
}

func (r *Repo) OwnedPlanIDs(ctx context.Context, owner uuid.UUID) (ids []uuid.UUID, err error) {
	err = r.d.Conn(ctx).Raw(`SELECT DISTINCT plan_id FROM subscriptions WHERE user_id=? AND reseller AND NOT gift_card ORDER BY plan_id`, owner).Scan(&ids).Error
	return
}
func (r *Repo) DigestHead(ctx context.Context, owner, id uuid.UUID) (DigestHead, bool, error) {
	var h DigestHead
	q := r.d.Conn(ctx).Raw(`SELECT plan_version_id AS version, device_limit,(SELECT min(occurred_at) FROM subscription_events WHERE subscription_id=s.id AND event_type='first_use') AS first_use,(SELECT max(f.last_pull) FROM subscription_credentials c CROSS JOIN LATERAL (SELECT max(l.fetched_at) AS last_pull FROM subscription_fetch_log l WHERE l.credential_id=c.id AND l.subscription_id=s.id AND l.result='ok' AND NOT l.ops) f WHERE c.subscription_id=s.id) AS last_pull FROM subscriptions s WHERE id=? AND user_id=? AND reseller AND NOT gift_card`, id, owner).Scan(&h)
	return h, q.RowsAffected == 1, q.Error
}
func (r *Repo) DigestDays(ctx context.Context, owner, id uuid.UUID, start, end time.Time) (days []DigestDay, err error) {
	err = r.d.Conn(ctx).Raw(`SELECT to_char(fetched_at AT TIME ZONE 'Asia/Shanghai','YYYY-MM-DD') AS day,count(*) AS n,min(fetched_at) AS first,max(fetched_at) AS last FROM subscriptions s JOIN subscription_credentials c ON c.subscription_id=s.id JOIN subscription_fetch_log l ON l.credential_id=c.id AND l.subscription_id=s.id WHERE s.id=? AND s.user_id=? AND s.reseller AND NOT s.gift_card AND l.result='ok' AND NOT l.ops AND l.fetched_at>=? AND l.fetched_at<=? GROUP BY 1 ORDER BY 1 DESC`, id, owner, start, end).Scan(&days).Error
	return
}
