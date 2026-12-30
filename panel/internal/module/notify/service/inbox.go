package service

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/google/uuid"
)

// EventRetentionDays 是去重键的保留期（任务模块引用）。站内信与投递记录按后台「数据保留」的 delivery_days。
const EventRetentionDays = 400

// preferenceCatalog 是固定 5 项通知偏好目录（顺序固定）。营销类只有后台群发邮件（registry 的 admin.broadcast），没有 Telegram 一格；库里有 CHECK notification_preferences_marketing_email_only 兜底（迁移 00065）。
var preferenceCatalog = []Preference{
	{Category: "transactional", Channel: "email", Enabled: true, Locked: true},
	{Category: "transactional", Channel: "telegram", Enabled: true, Locked: true},
	{Category: "service", Channel: "email", Enabled: true},
	{Category: "service", Channel: "telegram", Enabled: true},
	{Category: "marketing", Channel: "email", Enabled: true},
}

func validPreference(category, channel string) bool {
	for _, p := range preferenceCatalog {
		if p.Category == category && p.Channel == channel {
			return true
		}
	}
	return false
}

// Inbox 返回本人最近的站内信（onlyUnread 只看未读，limit 由 handler 夹在 1–100）与全部未读数。
func (s *Service) Inbox(ctx context.Context, userID uuid.UUID, onlyUnread bool, limit int) ([]InboxEntry, int64, error) {
	rows, err := s.store.ListInbox(ctx, userID, onlyUnread, limit)
	if err != nil {
		return nil, 0, err
	}
	unread, err := s.store.CountUnread(ctx, userID)
	if err != nil {
		return nil, 0, err
	}
	out := make([]InboxEntry, 0, len(rows))
	for _, r := range rows {
		out = append(out, InboxEntry{
			ID:      r.ID,
			Code:    r.TemplateCode,
			Subject: r.Subject,
			Body:    r.Body,
			Target:  r.Target,
			SentAt:  r.CreatedAt,
			ReadAt:  r.ReadAt,
		})
	}
	return out, unread, nil
}

// MarkInboxRead 把本人的一条站内信标为已读；不存在、不属于本人或已读都不算错。
func (s *Service) MarkInboxRead(ctx context.Context, userID, id uuid.UUID) error {
	return s.store.MarkInboxRead(ctx, userID, id)
}

// ticketTarget 是「工单有新回复」站内信点开去的用户端页面：那张工单的详情（前端 hash 路由 #/tickets/<id>）。
// 看过工单时按它找回指向这张工单的站内信标已读，所以写与读共用这一处。
func ticketTarget(ticketID uuid.UUID) string { return "/tickets/" + ticketID.String() }

// NotifyTicketReplied 给提单人写「工单有新回复」（模板 ticket.replied，变量 subject）：在调用方事务里执行，
// 去重键 "ticket-replied:" + 回复 id（同一条回复只通知一次）；站内信记 target 指向这张工单。
func (s *Service) NotifyTicketReplied(ctx context.Context, userID, ticketID, messageID uuid.UUID, subject string) error {
	return s.notifyUser(ctx, userID, TemplateTicketReplied, map[string]string{"subject": subject},
		"ticket-replied:"+messageID.String(), ticketTarget(ticketID))
}

// UnreadTicketReplies 返回本人指向这张工单的未读「工单有新回复」站内信 id。
// 看工单时要在读回复之前取：之后才到的回复用户这次没看到，它的站内信不能跟着标已读。
// 只认带 target 的站内信：记 target 之前写的那些对不上是哪张工单，仍要在消息页点开或全部已读。
func (s *Service) UnreadTicketReplies(ctx context.Context, userID, ticketID uuid.UUID) ([]uuid.UUID, error) {
	return s.store.UnreadInboxIDsByTarget(ctx, userID, TemplateTicketReplied, ticketTarget(ticketID))
}

// MarkTicketRepliesRead 用户看过自己的工单后，把先前 UnreadTicketReplies 取到的那几条标已读；
// 真标了才在提交后给本人推 notifications.changed，外框未读数与消息页据此重拉。
func (s *Service) MarkTicketRepliesRead(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) error {
	n, err := s.store.MarkInboxReadIDs(ctx, userID, ids)
	if err != nil {
		return err
	}
	if n > 0 {
		s.rt.Notify(ctx, realtime.TopicNotifications, nil, realtime.ChannelUser(userID))
	}
	return nil
}

// MarkAllInboxRead 把本人全部未读站内信标为已读。
func (s *Service) MarkAllInboxRead(ctx context.Context, userID uuid.UUID) error {
	_, err := s.store.MarkAllInboxRead(ctx, userID)
	return err
}

// Preferences 返回本人的有效通知偏好：固定 5 项，没改过的取缺省，交易类恒开且 Locked。
func (s *Service) Preferences(ctx context.Context, userID uuid.UUID) ([]Preference, error) {
	stored, err := s.store.Preferences(ctx, userID)
	if err != nil {
		return nil, err
	}
	over := map[string]bool{}
	for _, p := range stored {
		over[p.Category+"/"+p.Channel] = p.Enabled
	}
	out := make([]Preference, len(preferenceCatalog))
	for i, item := range preferenceCatalog {
		p := item
		if !p.Locked {
			if v, ok := over[p.Category+"/"+p.Channel]; ok {
				p.Enabled = v
			}
		}
		out[i] = p
	}
	return out, nil
}

// SetPreference 改一项偏好。类别与渠道不在目录里 → 422 {"preference": "不支持的通知类别或渠道"}；交易类关闭 → errs.Newf(errs.ValidationFailed, "交易类通知无法关闭")。
func (s *Service) SetPreference(ctx context.Context, userID uuid.UUID, category, channel string, enabled bool) error {
	if !validPreference(category, channel) {
		return errs.Invalid(map[string]string{"preference": "不支持的通知类别或渠道"})
	}
	if category == categoryTransactional && !enabled {
		return errs.Newf(errs.ValidationFailed, "交易类通知无法关闭")
	}
	return s.store.UpsertPreference(ctx, &model.Preference{
		UserID:   userID,
		Category: category,
		Channel:  channel,
		Enabled:  enabled,
	})
}

// PurgeInbox 删除早于 before 的站内信。
func (s *Service) PurgeInbox(ctx context.Context, before time.Time, batch int) (int, error) {
	return s.store.PurgeInbox(ctx, before, batch)
}

// PurgeEvents 删除早于 before 的去重键。
func (s *Service) PurgeEvents(ctx context.Context, before time.Time, batch int) (int, error) {
	return s.store.PurgeEvents(ctx, before, batch)
}
