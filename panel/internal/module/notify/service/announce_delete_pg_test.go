package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 删公告：没有表引用公告，一律物理删除。已发布的预检报 visible，删后用户端立刻看不到、后台列表也没了，审计留标题；
// 草稿、已过期的预检报不可见；再删、预检不存在的回 404。
func TestAnnouncementDeletePG(t *testing.T) {
	a := annSetup(t)
	user := a.insertTestUser(t, a.dir)

	live := annInput("线上公告")
	live.Publish = true
	liveID := a.annSave(t, live).ID
	draftID := a.annSave(t, annInput("草稿公告")).ID

	base := a.now
	a.now = base.Add(-2 * time.Hour)
	exp := base.Add(-time.Hour)
	expired := annInput("过期公告")
	expired.Publish, expired.ExpiresAt = true, &exp
	expiredID := a.annSave(t, expired).ID
	a.now = base

	for _, c := range []struct {
		id      uuid.UUID
		status  string
		visible bool
	}{
		{liveID, model.AnnouncementPublished, true},
		{draftID, model.AnnouncementDraft, false},
		{expiredID, model.AnnouncementPublished, false},
	} {
		pre, err := a.svc.PreviewDeleteAnnouncement(a.admin, c.id)
		if err != nil || pre.Status != c.status || pre.Visible != c.visible {
			t.Fatalf("预检 %s：%+v err=%v，期望 status=%s visible=%v", c.id, pre, err, c.status, c.visible)
		}
	}

	mine, err := a.svc.MyAnnouncements(a.ctx, user)
	if err != nil || len(mine) != 1 || mine[0].ID != liveID {
		t.Fatalf("删前用户端 %+v err=%v", mine, err)
	}
	if err := a.svc.DeleteAnnouncement(a.admin, liveID); err != nil {
		t.Fatal(err)
	}
	if mine, err = a.svc.MyAnnouncements(a.ctx, user); err != nil || len(mine) != 0 {
		t.Fatalf("删后用户端还看得到 %+v err=%v", mine, err)
	}
	list, err := a.svc.ListAnnouncements(a.admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list.Announcements {
		if x.ID == liveID {
			t.Fatal("删后后台列表还有")
		}
	}
	var titled bool
	for _, ev := range a.audit.events {
		if ev.Action == annAuditActionDeleted && ev.ResourceID != nil && *ev.ResourceID == liveID {
			before, _ := ev.Data["before"].(map[string]any)
			titled = before["title"] == "线上公告"
		}
	}
	if !titled {
		t.Fatalf("审计没留标题 %+v", a.audit.events)
	}

	if err := a.svc.DeleteAnnouncement(a.admin, liveID); !isCode(err, errs.NotFound) {
		t.Fatalf("再删 %v", err)
	}
	if _, err := a.svc.PreviewDeleteAnnouncement(a.admin, liveID); !isCode(err, errs.NotFound) {
		t.Fatalf("再预检 %v", err)
	}
	if err := a.svc.DeleteAnnouncement(a.admin, draftID); err != nil {
		t.Fatalf("删草稿 %v", err)
	}
}
