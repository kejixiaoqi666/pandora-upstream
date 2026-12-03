package repo

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/giftcard/model"
)

// CodeCounts 是一个模板下的码数与已兑换数。
type CodeCounts struct{ Total, Used int64 }

// CreateTemplate 插入模板，再插奖池。
func (r *Repo) CreateTemplate(ctx context.Context, t *model.Template, prizes []model.Prize) error {
	if err := checkTemplateMoney(t, prizes); err != nil {
		return err
	}
	conn := r.d.Conn(ctx)
	if err := conn.Create(t).Error; err != nil {
		return mapErr(err)
	}
	if err := conn.Raw("SELECT * FROM gift_card_templates WHERE id = ?", t.ID).Scan(t).Error; err != nil {
		return mapErr(err)
	}
	if len(prizes) > 0 {
		for i := range prizes {
			prizes[i].TemplateID = t.ID
		}
		if err := conn.Create(&prizes).Error; err != nil {
			return mapErr(err)
		}
	}
	return nil
}

// UpdateTemplate 按 id 更新模板可改列，并整池替换奖池；已删除的不改，回 false。
func (r *Repo) UpdateTemplate(ctx context.Context, t *model.Template, prizes []model.Prize) (bool, error) {
	if err := checkTemplateMoney(t, prizes); err != nil {
		return false, err
	}
	conn := r.d.Conn(ctx)
	cols := map[string]any{
		"name":             t.Name,
		"status":           t.Status,
		"balance_amount":   t.BalanceAmount,
		"traffic_bytes":    t.TrafficBytes,
		"expire_days":      t.ExpireDays,
		"reset_quota":      t.ResetQuota,
		"plan_id":          t.PlanID,
		"price_id":         t.PriceID,
		"new_user_only":    t.NewUserOnly,
		"paid_user_only":   t.PaidUserOnly,
		"max_use_per_user": t.MaxUsePerUser,
		"updated_at":       now(),
	}
	res := conn.Model(&model.Template{}).Where("id = ? AND deleted_at IS NULL", t.ID).Updates(cols)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	if res.RowsAffected != 1 {
		return false, nil
	}
	if err := conn.Exec("DELETE FROM gift_card_prizes WHERE template_id = ?", t.ID).Error; err != nil {
		return false, mapErr(err)
	}
	if len(prizes) > 0 {
		for i := range prizes {
			prizes[i].TemplateID = t.ID
		}
		if err := conn.Create(&prizes).Error; err != nil {
			return false, mapErr(err)
		}
	}
	return true, nil
}

// TemplateByID 按 id 读模板；forUpdate 为真加 FOR UPDATE。
func (r *Repo) TemplateByID(ctx context.Context, id uuid.UUID, forUpdate bool) (model.Template, bool, error) {
	var t model.Template
	err := r.d.Conn(ctx).Raw("SELECT * FROM gift_card_templates WHERE id = ?"+forUpdateSuffix(forUpdate), id).Scan(&t).Error
	if err != nil {
		return model.Template{}, false, mapErr(err)
	}
	if t.ID == uuid.Nil {
		return model.Template{}, false, nil
	}
	return t, true, nil
}

// ShareLockTemplate 给模板行加共享锁（FOR SHARE）并持到提交：兑换与生码用它，与删模板（FOR UPDATE）互斥，
// 删除提交后再读就是新状态，不会在已删除的模板上兑出或生出码。
func (r *Repo) ShareLockTemplate(ctx context.Context, id uuid.UUID) error {
	return mapErr(r.d.Conn(ctx).Exec("SELECT 1 FROM gift_card_templates WHERE id = ? FOR SHARE", id).Error)
}

// ListTemplates 列出模板：deleted 为真只列已删除（软删）的，否则列未归档的（已删除的一定已归档，不在其中）。
func (r *Repo) ListTemplates(ctx context.Context, deleted bool) ([]model.Template, error) {
	var out []model.Template
	q := r.d.Conn(ctx).Where("status <> ?", "archived")
	if deleted {
		q = r.d.Conn(ctx).Where("deleted_at IS NOT NULL")
	}
	err := q.Order("created_at DESC, id DESC").Find(&out).Error
	return out, mapErr(err)
}

// PrizesByTemplates 批量取奖池并按模板分组。
func (r *Repo) PrizesByTemplates(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]model.Prize, error) {
	out := make(map[uuid.UUID][]model.Prize)
	if len(ids) == 0 {
		return out, nil
	}
	var rows []model.Prize
	if err := r.d.Conn(ctx).Where("template_id IN ?", ids).
		Order("template_id, position").Find(&rows).Error; err != nil {
		return nil, mapErr(err)
	}
	for _, p := range rows {
		out[p.TemplateID] = append(out[p.TemplateID], p)
	}
	return out, nil
}

// CodeCountsByTemplates 批量统计各模板下的码数与已兑换数。
func (r *Repo) CodeCountsByTemplates(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]CodeCounts, error) {
	out := make(map[uuid.UUID]CodeCounts)
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.d.Conn(ctx).Raw(`
		SELECT template_id,
		       count(*) AS total,
		       count(*) FILTER (WHERE status = 'used') AS used
		FROM gift_card_codes WHERE template_id IN ? GROUP BY template_id`, ids).Rows()
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	for rows.Next() {
		var tid uuid.UUID
		var cc CodeCounts
		if err := rows.Scan(&tid, &cc.Total, &cc.Used); err != nil {
			return nil, err
		}
		out[tid] = cc
	}
	return out, mapErr(rows.Err())
}

func checkTemplateMoney(t *model.Template, prizes []model.Prize) error {
	if err := checkMoney(t.BalanceAmount); err != nil {
		return err
	}
	for _, p := range prizes {
		if err := checkMoney(p.BalanceAmount); err != nil {
			return err
		}
	}
	return nil
}
