package repo

import (
	"context"
	"time"
)

// 溯源「操作」排行：把用户自己的关键操作按类型分组（登录、登录失败、注册、换链接、改密、下单、支付）按来源 IP 数。
// 支付的审计行（payment.succeeded）是支付商回调写的，来源 IP 是支付商的；这里按订单号回挂到下单（order.created、
// balance.topup_created）那一行的 IP，所以算的是用户下单时的真实来源。后台代开、分销代开的订单没有这一行，挂不上，另数。

// traceActionsEvCTE 是两条查询共用的事件集：先是各分组的普通审计行，再是回挂了下单 IP 的支付行。参数：两个 since。
const traceActionsEvCTE = `
WITH ev AS (
  SELECT e.occurred_at, e.ip_hash, e.ip_enc, e.actor_kind, e.actor_id,
         CASE e.action
           WHEN 'user.login' THEN 'login'
           WHEN 'user.login_failed' THEN 'login_failed'
           WHEN 'user.registered' THEN 'registered'
           WHEN 'subscription.link_copied' THEN 'link'
           WHEN 'subscription.link_rotated' THEN 'link'
           WHEN 'user.password_changed' THEN 'password'
           WHEN 'user.password_reset' THEN 'password'
           WHEN 'user.password_reset_requested' THEN 'password'
           ELSE 'order'
         END AS grp
    FROM audit_events e
   WHERE e.occurred_at > ? AND e.ip_hash IS NOT NULL AND e.actor_kind IN ('user', 'anonymous') AND NOT e.ops
     AND e.action IN ('user.login', 'user.login_failed', 'user.registered', 'subscription.link_copied', 'subscription.link_rotated',
                      'user.password_changed', 'user.password_reset', 'user.password_reset_requested',
                      'order.created', 'balance.topup_created', 'subscription.plan_change_created', 'subscription.renewal_created')
     AND (e.action <> 'user.login' OR e.outcome = 'success')
  UNION ALL
  SELECT p.occurred_at, o.ip_hash, o.ip_enc, 'user'::text, o.actor_id, 'payment'::text
    FROM audit_events p
    JOIN LATERAL (
      SELECT q.ip_hash, q.ip_enc, q.actor_id FROM audit_events q
       WHERE q.resource_id = p.resource_id AND q.resource_type = 'order'
         AND q.action IN ('order.created', 'balance.topup_created') AND q.actor_kind = 'user' AND q.ip_hash IS NOT NULL
       ORDER BY q.occurred_at LIMIT 1) o ON true
   WHERE p.action = 'payment.succeeded' AND p.occurred_at > ? AND NOT p.ops
)`

// TraceActionGroupRow 是一个操作类型在窗内的合计。
type TraceActionGroupRow struct {
	Grp      string `gorm:"column:grp"`
	Events   int    `gorm:"column:events"`
	IPs      int    `gorm:"column:ips"`
	Accounts int    `gorm:"column:accounts"`
}

// TraceActionIPRow 是一个来源 IP 上一个操作类型的次数（同一 IP 多行）。
type TraceActionIPRow struct {
	IPKey    string    `gorm:"column:ip_key"`
	IPEnc    []byte    `gorm:"column:ip_enc"`
	Grp      string    `gorm:"column:grp"`
	N        int       `gorm:"column:n"`
	Accounts int       `gorm:"column:accounts"`
	LastAt   time.Time `gorm:"column:last_at"`
}

// TraceActionGroups 返回各操作类型在 since 之后的合计。
func (r *Repo) TraceActionGroups(ctx context.Context, since time.Time) ([]TraceActionGroupRow, error) {
	var rows []TraceActionGroupRow
	err := r.d.Conn(ctx).Raw(traceActionsEvCTE+`
SELECT grp, count(*)::int AS events, count(DISTINCT ip_hash)::int AS ips,
       (count(DISTINCT actor_id) FILTER (WHERE actor_kind = 'user'))::int AS accounts
  FROM ev GROUP BY grp ORDER BY events DESC, grp`, since, since).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return []TraceActionGroupRow{}, nil
	}
	return rows, nil
}

// TraceActionIPs 返回操作总数最多的前 limit 个来源 IP，每个 IP 一个操作类型一行；Accounts 是该 IP 上该类型的不同账号数。
func (r *Repo) TraceActionIPs(ctx context.Context, since time.Time, limit int) ([]TraceActionIPRow, error) {
	var rows []TraceActionIPRow
	err := r.d.Conn(ctx).Raw(traceActionsEvCTE+`,
per AS (
  SELECT ip_hash, grp, count(*)::int AS n,
         (count(DISTINCT actor_id) FILTER (WHERE actor_kind = 'user'))::int AS accounts,
         max(occurred_at) AS last_at, max(ip_enc) AS ip_enc
    FROM ev GROUP BY ip_hash, grp
), top AS (
  SELECT ip_hash, sum(n) AS total FROM per GROUP BY ip_hash ORDER BY total DESC, ip_hash LIMIT ?
)
SELECT encode(per.ip_hash, 'hex') AS ip_key, per.ip_enc, per.grp, per.n, per.accounts, per.last_at
  FROM per JOIN top ON top.ip_hash = per.ip_hash
 ORDER BY top.total DESC, per.ip_hash, per.n DESC`, since, since, limit).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return []TraceActionIPRow{}, nil
	}
	return rows, nil
}

// TraceUnmatchedPayments 数窗内挂不上下单 IP 的成功支付（后台或分销代开的订单没有用户下单那一行）。
func (r *Repo) TraceUnmatchedPayments(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := r.d.Conn(ctx).Raw(`
SELECT count(*)::int FROM audit_events p
 WHERE p.action = 'payment.succeeded' AND p.occurred_at > ? AND NOT p.ops
   AND NOT EXISTS (
     SELECT 1 FROM audit_events q
      WHERE q.resource_id = p.resource_id AND q.resource_type = 'order'
        AND q.action IN ('order.created', 'balance.topup_created') AND q.actor_kind = 'user' AND q.ip_hash IS NOT NULL)`, since).Scan(&n).Error
	return n, err
}
