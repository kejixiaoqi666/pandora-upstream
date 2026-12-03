package repo

import (
	"context"

	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// InsiderFilter 是内鬼名单列表的筛选。
type InsiderFilter struct {
	Kind, Q       string
	Limit, Offset int
}

// InsiderCounts 是整张名单按类型的条数（不受筛选影响）。
type InsiderCounts struct{ Emails, IPs int64 }

// ListInsiders 分页列内鬼名单，新的在前；返回满足条件的总数。
func (r *Repo) ListInsiders(ctx context.Context, f InsiderFilter) ([]model.Insider, int64, error) {
	q := r.d.Conn(ctx).Model(&model.Insider{})
	if f.Kind != "" {
		q = q.Where("kind = ?", f.Kind)
	}
	if f.Q != "" {
		pat := db.ContainsPattern(f.Q)
		q = q.Where("(value ILIKE ? ESCAPE '\\' OR label ILIKE ? ESCAPE '\\' OR note ILIKE ? ESCAPE '\\')", pat, pat, pat)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.Insider
	err := q.Order("created_at DESC, id DESC").Limit(f.Limit).Offset(f.Offset).Find(&rows).Error
	return rows, total, err
}

// CountInsiders 按类型数整张名单。
func (r *Repo) CountInsiders(ctx context.Context) (InsiderCounts, error) {
	var rows []struct {
		Kind string
		N    int64
	}
	if err := r.d.Conn(ctx).Model(&model.Insider{}).Select("kind, count(*) AS n").Group("kind").Scan(&rows).Error; err != nil {
		return InsiderCounts{}, err
	}
	var c InsiderCounts
	for _, x := range rows {
		if x.Kind == "email" {
			c.Emails = x.N
		} else {
			c.IPs = x.N
		}
	}
	return c, nil
}

// InsertInsiders 批量加；已存在的（同类型、值）跳过，返回真正新增的条数。
func (r *Repo) InsertInsiders(ctx context.Context, rows []model.Insider) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	res := r.d.Conn(ctx).Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&rows, 500)
	return res.RowsAffected, res.Error
}
