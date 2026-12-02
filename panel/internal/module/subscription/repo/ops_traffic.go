package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// OpsTrafficMatch 是按「当前订阅的主流量配额行」筛用户的条件，nil 的项不限。
type OpsTrafficMatch struct {
	Now time.Time
	// UsedMin / UsedMax 是已用字节的闭区间
	UsedMin *int64
	UsedMax *int64
	// PctMin 是已用占上限的百分比下限：已用 ×100 ≥ 上限 × PctMin；不限量（上限为空）的不满足，上限为 0 的算已用满
	PctMin *int
}

// OpsTrafficRow 是一个用户当前订阅的主流量配额行。
type OpsTrafficRow struct {
	UserID   uuid.UUID `gorm:"column:user_id"`
	Consumed int64     `gorm:"column:consumed"`
}

// currentTrafficCTE 取每个用户「当前订阅」（与到期筛选同一排序）的主流量配额行：
// traffic.bytes 里 period_start 最新、同起点按 period 升序的第一条（与后台列表「本期流量」显示的那一条同口径，见 service.sortQuotas）。
// 占位：limitUsers 为真时先是用户 id 数组（WHERE），然后是 now（ORDER BY 里的 liveCond）。
func currentTrafficCTE(limitUsers bool) string {
	where := ""
	if limitUsers {
		where = " WHERE s.user_id = ANY(CAST(? AS uuid[]))"
	}
	return `
		WITH cur AS (
		  SELECT DISTINCT ON (s.user_id) s.user_id, s.id AS sub_id
		    FROM subscriptions s` + where + `
		   ORDER BY s.user_id, (` + liveCond + `) DESC, s.current_period_end DESC, s.created_at DESC, s.id DESC),
		main AS (
		  SELECT DISTINCT ON (q.subscription_id) q.subscription_id, q.consumed, q.limit_value
		    FROM quota_balances q
		    JOIN cur ON cur.sub_id = q.subscription_id
		   WHERE q.metric = 'traffic.bytes'
		   ORDER BY q.subscription_id, q.period_start DESC, q.period ASC)`
}

// OpsTrafficUsers 按当前订阅的主流量配额行筛用户 id（升序）；没有订阅或没有流量配额行的用户不会命中。
func (r *Repo) OpsTrafficUsers(ctx context.Context, m OpsTrafficMatch) ([]uuid.UUID, error) {
	q := currentTrafficCTE(false) + `
		SELECT cur.user_id
		  FROM cur JOIN main ON main.subscription_id = cur.sub_id
		 WHERE true`
	args := []any{m.Now}
	if m.UsedMin != nil {
		q += ` AND main.consumed >= ?`
		args = append(args, *m.UsedMin)
	}
	if m.UsedMax != nil {
		q += ` AND main.consumed <= ?`
		args = append(args, *m.UsedMax)
	}
	if m.PctMin != nil {
		q += ` AND main.limit_value IS NOT NULL AND main.consumed::numeric * 100 >= main.limit_value::numeric * ?`
		args = append(args, *m.PctMin)
	}
	q += ` ORDER BY cur.user_id`
	var out []uuid.UUID
	if err := r.d.Conn(ctx).Raw(q, args...).Scan(&out).Error; err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []uuid.UUID{}, nil
	}
	return out, nil
}

// OpsTrafficByUsers 批量取用户当前订阅主流量配额行的已用字节；没有订阅或没有流量配额行的用户不在结果里。
func (r *Repo) OpsTrafficByUsers(ctx context.Context, userIDs []uuid.UUID, now time.Time) ([]OpsTrafficRow, error) {
	if len(userIDs) == 0 {
		return []OpsTrafficRow{}, nil
	}
	var out []OpsTrafficRow
	err := r.d.Conn(ctx).Raw(currentTrafficCTE(true)+`
		SELECT cur.user_id, main.consumed
		  FROM cur JOIN main ON main.subscription_id = cur.sub_id`,
		uuidArray(userIDs), now).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if out == nil {
		return []OpsTrafficRow{}, nil
	}
	return out, nil
}
