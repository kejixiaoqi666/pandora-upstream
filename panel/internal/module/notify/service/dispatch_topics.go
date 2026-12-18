package service

import (
	"context"
	"errors"
	"strings"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"go.uber.org/zap"
)

// adminTopic 按管理员模板代码挑管理员群组里的话题（message_thread_id），0 = 群主线。
// 四类（2026-11-29 用户定）：收款（收款、充值、迟到付款、到账待处理）、工单、告警（节点防御、数据巡检）、日报。
func adminTopic(code string, ex settingssvc.TelegramExtras) int64 {
	switch code {
	case TemplateAdminOrderPaid, TemplateAdminLateApplied, TemplateAdminLateHeld:
		return ex.AdminTopicPaid
	case TemplateAdminTicketOpened, TemplateAdminTicketReplied:
		return ex.AdminTopicTicket
	case TemplateAdminIntegrityAlert, TemplateAdminDefenseAlert:
		return ex.AdminTopicAlert
	case codeAdminDailyReport:
		return ex.AdminTopicDaily
	}
	return 0
}

// isThreadMissing 判断是不是「话题不存在」：话题被删、填错 id，或群没开话题。
func isThreadMissing(err error) bool {
	var te *TelegramError
	if !errors.As(err, &te) {
		return false
	}
	d := strings.ToLower(te.Detail)
	return strings.Contains(d, "thread not found") || strings.Contains(d, "topic_deleted") || strings.Contains(d, "topic closed")
}

// sendTelegramRouted 发一条 Telegram：只有管理员模板、收件是群组（负数 chat id）时才按话题发；
// 话题不存在时去掉话题再发一次到群主线，免得填错话题就整类提醒全丢。读扩展设置失败也发主线。
func (s *Service) sendTelegramRouted(ctx context.Context, token string, chatID int64, code, text string) (int64, error) {
	var thread int64
	if chatID < 0 && strings.HasPrefix(code, "admin.") {
		if ex, err := s.settings.TelegramExtras(ctx); err == nil {
			thread = adminTopic(code, ex)
		} else {
			plog.From(ctx).Warn("notify: 读取 Telegram 话题设置失败，发到群主线", zap.Error(err))
		}
	}
	msgID, err := s.tg.SendMessage(ctx, token, chatID, thread, text)
	if err != nil && thread != 0 && isThreadMissing(err) {
		plog.From(ctx).Warn("notify: Telegram 话题不存在，改发群主线",
			zap.String("template", code), zap.Int64("thread", thread))
		return s.tg.SendMessage(ctx, token, chatID, 0, text)
	}
	return msgID, err
}
