package service

import (
	"context"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/notify/model"
	"github.com/aegispanel/aegis/internal/module/notify/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// AnnouncementDeletePreview 是删公告前给后台看的：现在的状态，与用户端此刻是否看得到（已发布且没过期）。
// 没有任何表引用公告，所以一律物理删除、不会被拦。
type AnnouncementDeletePreview struct {
	Status  string
	Visible bool
}

// PreviewDeleteAnnouncement 删除前预检：只读，不改数据。
func (s *Service) PreviewDeleteAnnouncement(ctx context.Context, id uuid.UUID) (AnnouncementDeletePreview, error) {
	var out AnnouncementDeletePreview
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		cur, ok, err := s.store.LockAnnouncement(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		out = AnnouncementDeletePreview{Status: cur.Status, Visible: s.announcementLive(cur)}
		return nil
	})
	return out, err
}

// DeleteAnnouncement 删除一条公告：没有任何表引用公告（用户端不记已读），按「没被引用的真删」物理删除（C2，待拍板清单第 39 项），
// 已发布的从用户端立刻消失。审计里留标题、状态与版本，删除人与时间以审计为准（删了没有「已删除」列表可看）。
func (s *Service) DeleteAnnouncement(ctx context.Context, id uuid.UUID) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		cur, ok, err := s.store.LockAnnouncement(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		if ok, err := s.store.DeleteAnnouncement(ctx, id); err != nil {
			return err
		} else if !ok {
			return errs.New(errs.NotFound)
		}
		s.announcementChanged(ctx, realtime.OpDelete, id)
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       annAuditActionDeleted,
			ResourceType: annResourceType,
			ResourceID:   &id,
			Data: map[string]any{
				"before": map[string]any{"title": cur.Title, "status": cur.Status, "version": cur.Version},
			},
		})
	})
}

// announcementLive 报告用户端此刻看不看得到这条公告：已发布、在时间窗内。定向（套餐、用户组）不算在内。
func (s *Service) announcementLive(a repo.AnnouncementRow) bool {
	now := s.now()
	return a.Status == model.AnnouncementPublished &&
		(a.PublishAt == nil || !a.PublishAt.After(now)) &&
		(a.ExpiresAt == nil || a.ExpiresAt.After(now))
}
