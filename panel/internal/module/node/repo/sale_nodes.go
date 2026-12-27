package repo

// 给别的模块的节点事实批量读：catalog 的独立节点商品（名字、退役、售卖开关）、subscription 的独立节点授权列表（名字）、
// usage 的流量与用量聚合（名称与展示名）。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// SaleNodeRow 是节点在售卖上的事实（含已删除的节点）。
type SaleNodeRow struct {
	ID                  uuid.UUID
	Name                string
	RetiredAt           *time.Time
	DeletedAt           *time.Time
	AllowStandaloneSale bool
}

// SaleNodeFacts 批量取节点的展示名（展示名优先、没有用名称）、退役与删除时刻、独立售卖开关，含已删除的节点。一条 SQL。
func (r *Repo) SaleNodeFacts(ctx context.Context, ids []uuid.UUID) ([]SaleNodeRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []SaleNodeRow
	err := r.d.Conn(ctx).Raw(`
		SELECT id, coalesce(nullif(display_name, ''), name) AS name, retired_at, deleted_at, allow_standalone_sale
		  FROM nodes WHERE id IN ?`, ids).Scan(&rows).Error
	return rows, err
}

// NodeLabelRow 是节点的名称与展示名（原值，展示名可空）。
type NodeLabelRow struct {
	ID          uuid.UUID `gorm:"column:id"`
	Name        string    `gorm:"column:name"`
	DisplayName *string   `gorm:"column:display_name"`
	CountryCode *string   `gorm:"column:country_code"`
	Deleted     bool      `gorm:"column:deleted"`
}

// NodeLabels 批量取节点的名称、展示名与地区，含已删除的节点（usage 的流量与用量聚合只有节点 id，名字在这里补）。一条 SQL。
func (r *Repo) NodeLabels(ctx context.Context, ids []uuid.UUID) ([]NodeLabelRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var rows []NodeLabelRow
	err := r.d.Conn(ctx).Raw(`SELECT id, name, display_name, country_code, deleted_at IS NOT NULL AS deleted FROM nodes WHERE id IN ?`, ids).Scan(&rows).Error
	return rows, err
}

// NodeDisplayNames 是这些节点的展示名（展示名优先、没有用名称），含已删除的节点（独立节点授权列表要显示被删节点的名字）。
func (r *Repo) NodeDisplayNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := make(map[uuid.UUID]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []struct {
		ID   uuid.UUID
		Name string
	}
	if err := r.d.Conn(ctx).Raw(
		`SELECT id, coalesce(nullif(display_name, ''), name) AS name FROM nodes WHERE id IN ?`, ids).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row.Name
	}
	return out, nil
}
