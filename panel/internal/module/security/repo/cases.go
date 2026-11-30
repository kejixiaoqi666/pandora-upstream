package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// 案件与证据快照的访问。

// ErrCaseConflict 是并发修改（revision 对不上）或同一账号已有进行中案件。
var ErrCaseConflict = errors.New("guard: case conflict")

// ErrCaseNotFound 是案件不存在。
var ErrCaseNotFound = errors.New("guard: case not found")

var caseErrs = db.ConstraintErrors{ByName: map[string]error{"guard_cases_one_open_idx": ErrCaseConflict}}

// CreateCase 建案件；同一账号已有进行中的案件时返回 ErrCaseConflict 和那个案件的 id。
func (r *Repo) CreateCase(ctx context.Context, c *model.Case) (uuid.UUID, error) {
	c.Revision = 1
	c.UpdatedAt = time.Now()
	// 先查：事务里唯一约束报错会让整个事务作废，之后什么都做不了
	var open model.Case
	if e := r.d.Conn(ctx).Where("user_id = ? AND status = 'open'", c.UserID).Take(&open).Error; e == nil {
		return open.ID, ErrCaseConflict
	} else if !errors.Is(e, gorm.ErrRecordNotFound) {
		return uuid.Nil, e
	}
	// 并发的另一个请求抢先建了：撞的是「一个账号一个进行中案件」的部分唯一索引
	return uuid.Nil, caseErrs.Map(r.d.Conn(ctx).Create(c).Error)
}

// CaseByID 读案件。
func (r *Repo) CaseByID(ctx context.Context, id uuid.UUID) (*model.Case, error) {
	var c model.Case
	err := r.d.Conn(ctx).Where("id = ?", id).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrCaseNotFound
	}
	return &c, err
}

// CaseFilter 是案件列表的筛选。
type CaseFilter struct {
	Status        string
	UserID        *uuid.UUID
	Limit, Offset int
}

// ListCases 分页列案件，最近动过的在前。
func (r *Repo) ListCases(ctx context.Context, f CaseFilter) ([]model.Case, int64, error) {
	q := r.d.Conn(ctx).Model(&model.Case{})
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.UserID != nil {
		q = q.Where("user_id = ?", *f.UserID)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.Case
	err := q.Order("updated_at DESC, id DESC").Limit(f.Limit).Offset(f.Offset).Find(&rows).Error
	return rows, total, err
}

// CountOpenCases 数进行中的案件。
func (r *Repo) CountOpenCases(ctx context.Context) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Model(&model.Case{}).Where("status = 'open'").Count(&n).Error
	return n, err
}

// UpdateCase 按 revision 改案件：revision 对不上返回 ErrCaseConflict。updates 里不要带 revision 与 updated_at。
func (r *Repo) UpdateCase(ctx context.Context, id uuid.UUID, revision int, updates map[string]any) error {
	updates["revision"] = revision + 1
	updates["updated_at"] = time.Now()
	res := r.d.Conn(ctx).Model(&model.Case{}).Where("id = ? AND revision = ?", id, revision).Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrCaseConflict
	}
	return nil
}

// AddSnapshot 追加一份证据快照。
func (r *Repo) AddSnapshot(ctx context.Context, s *model.CaseSnapshot) error {
	return r.d.Conn(ctx).Create(s).Error
}

// SnapshotsOf 读案件的全部快照，新的在前。
func (r *Repo) SnapshotsOf(ctx context.Context, caseID uuid.UUID) ([]model.CaseSnapshot, error) {
	var rows []model.CaseSnapshot
	err := r.d.Conn(ctx).Where("case_id = ?", caseID).Order("taken_at DESC, id DESC").Find(&rows).Error
	return rows, err
}

// SnapshotByID 读一份快照（带案件 id 校验）。
func (r *Repo) SnapshotByID(ctx context.Context, caseID, id uuid.UUID) (*model.CaseSnapshot, error) {
	var s model.CaseSnapshot
	err := r.d.Conn(ctx).Where("case_id = ? AND id = ?", caseID, id).Take(&s).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrCaseNotFound
	}
	return &s, err
}

// OpenCaseOf 返回这批账号各自进行中的案件 id（没有案件的账号不在结果里）。
func (r *Repo) OpenCaseOf(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	out := map[uuid.UUID]uuid.UUID{}
	if len(userIDs) == 0 {
		return out, nil
	}
	var rows []model.Case
	if err := r.d.Conn(ctx).Select("id", "user_id").Where("status = 'open' AND user_id IN ?", userIDs).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, c := range rows {
		out[c.UserID] = c.ID
	}
	return out, nil
}
