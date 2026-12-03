package service

import (
	"context"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/content/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ActionDeleted 是删除一篇内容（全部版本）的审计动作。
const ActionDeleted = "content.deleted"

// DeletePreview 是删一篇内容前给后台看的：slug 与最新标题、共几个版本、其中几个已发布（用户端可能正在看）。
// 没有表引用内容页，所以一律物理删除、不会被拦。
type DeletePreview struct {
	Slug      string
	Title     string
	Versions  int
	Published int
}

// PreviewDelete 删除前预检：id 是这篇内容任一版本的 id，只读，不改数据。
func (s *Service) PreviewDelete(ctx context.Context, id uuid.UUID) (DeletePreview, error) {
	var out DeletePreview
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		rows, err := s.lockPageVersions(ctx, id)
		if err != nil {
			return err
		}
		out = previewOf(rows)
		return nil
	})
	return out, err
}

// Delete 删除一篇内容：id 是它任一版本的 id，同一个 slug 的全部版本一起物理删除（没有表引用内容页，
// 按「没被引用的真删」，C2，待拍板清单第 39 项）。删后用户端帮助中心里立刻没有，slug 可以重新用。
// 审计里留 slug、最新标题与版本数，删除人与时间以审计为准（删了没有「已删除」列表可看）。
func (s *Service) Delete(ctx context.Context, id uuid.UUID) (DeletePreview, error) {
	var out DeletePreview
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		rows, err := s.lockPageVersions(ctx, id)
		if err != nil {
			return err
		}
		out = previewOf(rows)
		// 版本数以真删掉的行数为准：锁住之后才插进来的新版本也一起删了，审计与回包要算上它
		n, err := s.repo.DeleteSlug(ctx, out.Slug)
		if err != nil {
			return err
		}
		out.Versions = int(n)
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionDeleted,
			ResourceType: ResourcePage,
			ResourceID:   &id,
			Data: map[string]any{
				"slug": out.Slug, "kind": rows[len(rows)-1].Kind,
				"before": map[string]any{"title": out.Title, "versions": out.Versions, "published": out.Published},
			},
		})
	})
	return out, err
}

// lockPageVersions 由一个版本的 id 找到它的 slug，锁住这篇内容的全部版本（版本升序）；不存在回 404。
func (s *Service) lockPageVersions(ctx context.Context, id uuid.UUID) ([]model.Page, error) {
	page, ok, err := s.repo.GetAdmin(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errs.New(errs.NotFound)
	}
	rows, err := s.repo.LockSlug(ctx, page.Slug)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errs.New(errs.NotFound)
	}
	return rows, nil
}

func previewOf(rows []model.Page) DeletePreview {
	latest := rows[len(rows)-1]
	out := DeletePreview{Slug: latest.Slug, Title: latest.Title, Versions: len(rows)}
	for _, r := range rows {
		if r.Status == StatusPublished {
			out.Published++
		}
	}
	return out
}
