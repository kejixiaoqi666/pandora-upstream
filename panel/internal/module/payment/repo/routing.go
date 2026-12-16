package repo

import (
	"context"
	"time"
)

// RouteEvidence 只返回汇总数，不把用户或订单标识带出查询。
type RouteEvidence struct {
	Code, Method       string
	Samples, Successes int
	LastSwitch         *time.Time
}

// RecentRouteEvidence 从实收倒查，不以意图终态推断到账（迟到款也算）。
// 每渠道走 (provider_id, paid_at) 取最近 500 笔，再按订单索引回看切换前的意图。
// 按发起时的方式归因，渠道回传的方式可能是别名。没有关联意图时只计正向。
func (r *Repo) RecentRouteEvidence(ctx context.Context, since time.Time) ([]RouteEvidence, error) {
	var rows []RouteEvidence
	err := r.d.Conn(ctx).Raw(`
	WITH paid AS MATERIALIZED (
	  SELECT p.id AS provider_id, x.user_id, x.order_id, x.paid_at,
	         COALESCE(i.method, x.method, '') AS method, i.created_at AS started
	  FROM payment_providers p
	  CROSS JOIN LATERAL (
	    SELECT user_id, order_id, payment_intent_id, paid_at, method
	    FROM payments WHERE provider_id = p.id AND paid_at >= ? AND status = 'succeeded'
	    ORDER BY paid_at DESC LIMIT 500
	  ) x
	  LEFT JOIN payment_intents i ON i.id = x.payment_intent_id AND i.provider_id = p.id
	    AND i.user_id = x.user_id AND i.order_id = x.order_id
	  WHERE p.adapter <> 'offline'
	), votes AS (
	  SELECT provider_id, method, user_id, true AS success, paid_at FROM paid
	  UNION ALL
	  SELECT prev.provider_id, x.method, x.user_id, false, x.paid_at
	  FROM paid x
	  CROSS JOIN LATERAL (
	    SELECT provider_id FROM payment_intents
	    WHERE order_id = x.order_id AND user_id = x.user_id AND method = x.method
	      AND created_at >= ? AND created_at < x.started
	    ORDER BY created_at DESC LIMIT 1
	  ) prev
	  WHERE x.method <> '' AND prev.provider_id <> x.provider_id
	), per_user AS (
	  SELECT provider_id, method, user_id, bool_or(success) AS success, max(paid_at) AS last_at
	  FROM votes GROUP BY provider_id, method, user_id
	)
	SELECT p.code, u.method, count(*) AS samples, count(*) FILTER (WHERE success) AS successes,
	       max(last_at) FILTER (WHERE NOT success) AS last_switch
	FROM per_user u JOIN payment_providers p ON p.id = u.provider_id
	GROUP BY p.code, u.method`, since, since).Scan(&rows).Error
	return rows, err
}
