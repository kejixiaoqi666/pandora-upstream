package repo

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/aegispanel/aegis/internal/module/notify/model"
)

// RaiseAlert 记一次告警：去重键第一次出现时插入，已有就把次数加 1、刷新最近时间与正文（确认状态不变）。
// inserted 为 true 表示这次是新的一条。
func (r *Repo) RaiseAlert(ctx context.Context, a model.AdminAlert) (id uuid.UUID, inserted bool, err error) {
	var row struct {
		ID       uuid.UUID `gorm:"column:id"`
		Inserted bool      `gorm:"column:inserted"`
	}
	res := r.d.Conn(ctx).Raw(
		`INSERT INTO admin_alerts (source, severity, dedup_key, title, server, detail, advice, trace)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (dedup_key) DO UPDATE
		    SET hits = admin_alerts.hits + 1,
		        last_at = now(),
		        severity = EXCLUDED.severity,
		        title = EXCLUDED.title,
		        server = EXCLUDED.server,
		        detail = EXCLUDED.detail,
		        advice = EXCLUDED.advice,
		        trace = EXCLUDED.trace
		 RETURNING id, (xmax = 0) AS inserted`,
		a.Source, a.Severity, a.DedupKey, a.Title, a.Server, a.Detail, a.Advice, a.Trace).Scan(&row)
	if res.Error != nil {
		return uuid.Nil, false, res.Error
	}
	return row.ID, row.Inserted, nil
}

// ListAlerts 按最近触发时间倒序翻页；openOnly 只看没确认的。返回这一页与符合条件的总数。
func (r *Repo) ListAlerts(ctx context.Context, openOnly bool, limit, offset int) ([]model.AdminAlert, int64, error) {
	base := func() *gorm.DB {
		q := r.d.Conn(ctx).Model(&model.AdminAlert{})
		if openOnly {
			q = q.Where("acked_at IS NULL")
		}
		return q
	}
	var total int64
	if err := base().Count(&total).Error; err != nil {
		return nil, 0, err
	}
	out := []model.AdminAlert{}
	if err := base().Order("last_at DESC, id DESC").Limit(limit).Offset(offset).Find(&out).Error; err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// CountOpenAlerts 数还没确认的告警。
func (r *Repo) CountOpenAlerts(ctx context.Context) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Model(&model.AdminAlert{}).Where("acked_at IS NULL").Count(&n).Error
	return n, err
}

// AckAlert 确认一条告警，返回这一行（确认后的状态）。found 为 false 表示不存在；changed 为 false 表示早已确认过。
func (r *Repo) AckAlert(ctx context.Context, id uuid.UUID, at time.Time) (a model.AdminAlert, found, changed bool, err error) {
	upd := r.d.Conn(ctx).Model(&model.AdminAlert{}).Where("id = ? AND acked_at IS NULL", id).Update("acked_at", at)
	if upd.Error != nil {
		return model.AdminAlert{}, false, false, upd.Error
	}
	res := r.d.Conn(ctx).Where("id = ?", id).Limit(1).Find(&a)
	if res.Error != nil {
		return model.AdminAlert{}, false, false, res.Error
	}
	return a, res.RowsAffected == 1, upd.RowsAffected == 1, nil
}

// AckAllAlerts 确认全部没确认的告警，返回条数。
func (r *Repo) AckAllAlerts(ctx context.Context, at time.Time) (int, error) {
	res := r.d.Conn(ctx).Model(&model.AdminAlert{}).Where("acked_at IS NULL").Update("acked_at", at)
	return int(res.RowsAffected), res.Error
}

// ResolveSystemAlerts 把这些组件还没收口的系统告警收口：没确认的标确认、正文后加「已自动恢复」，
// 去重键改成带 :resolved:<秒> 的新值，好让同一天再坏时 RaiseAlert 插一条新的，而不是给这条加次数（已确认的不会重新打开）。
func (r *Repo) ResolveSystemAlerts(ctx context.Context, components []string, at time.Time) (int, error) {
	res := r.d.Conn(ctx).Exec(`
		UPDATE admin_alerts
		   SET acked_at  = COALESCE(acked_at, ?),
		       detail    = left(detail, 293) || '（已自动恢复）',
		       dedup_key = left(dedup_key, 170) || ':resolved:' || extract(epoch FROM ?::timestamptz)::bigint
		 WHERE source = 'system'
		   AND split_part(dedup_key, ':', 2) = ANY(CAST(? AS text[]))
		   AND dedup_key NOT LIKE '%:resolved:%'`,
		at, at, "{"+strings.Join(components, ",")+"}")
	return int(res.RowsAffected), res.Error
}

// PurgeAlerts 删最近一次触发早于 before 的告警，每次至多 batch 行。
func (r *Repo) PurgeAlerts(ctx context.Context, before time.Time, batch int) (int, error) {
	res := r.d.Conn(ctx).Exec(
		`DELETE FROM admin_alerts WHERE id IN (SELECT id FROM admin_alerts WHERE last_at < ? ORDER BY last_at LIMIT ?)`, before, batch)
	return int(res.RowsAffected), res.Error
}
