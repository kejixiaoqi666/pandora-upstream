package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// 回复文案。
const (
	// 会话规范：每条回复以一个表意图标开头，一件事一句话；多行时按「图标 标签：值」逐行列出，块之间空一行
	tgDefaultStart = "👋 你好！请发送面板上显示的 8 位绑定码。" // /start 没配欢迎文案时
	tgNotBound     = "🔑 还没有绑定账号\n\n请在用户端「账号安全」页获取 8 位绑定码，发给我即可绑定。"
	// 没绑定、发来的又不是绑定码的样子（比如用户 ID、用户名）：说清楚不是，再说去哪拿
	tgNotACode = "🤔 这不是绑定码\n\n绑定码在用户端「账号安全 › Telegram › 绑定」里获取，8 位字母和数字，10 分钟内有效。"
	// 已绑定的人再发 /start 或随手发的文字：告诉他已经绑好了，不再要绑定码
	tgAlreadyBound  = "✅ 这个 Telegram 已经绑定了账号，提醒会发到这里，不用再发绑定码。"
	tgSubDisabled   = "🚫 这个命令没有开启。"
	tgNoLiveSub     = "📭 你还没有生效中的订阅。"
	tgUnbound       = "🔓 已解除绑定，以后不会再在这里收到通知。"
	tgTryLater      = "⏳ 暂时没办法处理，请稍后再试。"
	tgTicketReplied = "✅ 已回复工单。"
	// 私聊里回复工单提醒、核对时读库出错：这条回复没进工单，请管理员再发一次
	tgAdminReplyRetry = "⏳ 回复没送达，请稍后再试。"
	tgSubHeader       = "🔗 你的订阅链接\n⚠️ 相当于账号密码，请勿转发给他人："
	tgInactive        = "⛔ 账号已停用，暂时不能使用这个命令。"
	tgTestMessage     = "✅ 配置测试\n\n收到这条消息说明面板的 Telegram 通知已经通了。"
	tgBindInvalid     = "❌ 绑定码无效或已过期，请回到面板重新获取。"
	tgBindConflict    = "⚠️ 这个 Telegram 账号已经绑定了其它用户，或你的账号已经绑定过了。"
	tgBindOK          = "🎉 绑定成功，以后会在这里收到通知。"

	tgAdminReplyNotBound = "⚠️ 回复没有进工单：这个 Telegram 还没绑定管理员账号\n\n请到后台左下角头像菜单 › 「绑定 Telegram」获取绑定码发给我，绑好后重新回复这条提醒。"
	tgAdminReplyNotAdmin = "⚠️ 回复没有进工单：这个 Telegram 绑定的是普通用户账号，不是管理员\n\n请先发 /unbind 解除绑定，再到后台左下角头像菜单 › 「绑定 Telegram」获取绑定码发给我，绑好后重新回复这条提醒。"
)

// tgAdminReplyEvent 是 TG 回复工单去重键（tg-admin-reply:<chat_id>:<message_id>）在 notification_events 里的标签。
const tgAdminReplyEvent = "admin.tg_reply"

// parseBotCommand 拆出命令与参数：以 / 开头时 cmd 是第一个词去掉 / 与 @bot 后缀、转小写，arg 是其余部分去空白；不是命令时 cmd 为空串、arg 为原文去空白。
func parseBotCommand(text string) (cmd, arg string) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return "", trimmed
	}
	parts := strings.SplitN(trimmed, " ", 2)
	c := strings.TrimPrefix(parts[0], "/")
	if idx := strings.Index(c, "@"); idx >= 0 {
		c = c[:idx]
	}
	cmd = strings.ToLower(c)
	if len(parts) > 1 {
		arg = strings.TrimSpace(parts[1])
	}
	return cmd, arg
}

// startText 是 /start 的回复：后台配了欢迎文案用它，否则 tgDefaultStart。
func startText(ex settingssvc.TelegramExtras) string {
	msg := strings.TrimSpace(ex.StartMessage)
	if msg != "" {
		return msg
	}
	return tgDefaultStart
}

// commandsText 列出可用命令（/traffic、/unbind，开了 /sub 时加上）。
func commandsText(ex settingssvc.TelegramExtras) string {
	var sb strings.Builder
	sb.WriteString("🤖 可用命令\n\n")
	sb.WriteString("📊 /traffic - 查看订阅与用量\n")
	if ex.SubCommand {
		sb.WriteString("🔗 /sub - 获取订阅链接\n")
	}
	sb.WriteString("🔓 /unbind - 解除绑定")
	return sb.String()
}

// helpText 是认不得的命令的回复：可用命令，并提示可以直接发绑定码。
func helpText(ex settingssvc.TelegramExtras) string {
	return commandsText(ex) + "\n\n🔑 也可以直接向我发送 8 位绑定码绑定账号。"
}

// boundText 是已绑定的人发 /start 或普通文字时的回复：已经绑好了，加可用命令。
func boundText(ex settingssvc.TelegramExtras) string {
	return tgAlreadyBound + "\n\n" + commandsText(ex)
}

// formatTrafficReply 把生效中的订阅逐条列出：
//
//	「套餐名」（有备注名时接「 · 备注」）
//	流量：已用 X / 共 Y，剩余 Z   （取第一条 Metric == subsvc.MetricTraffic 的配额；共 Y 含本期赠送，即已用 + 剩余；
//	                              Limit 为 nil 写「流量：已用 X（不限量）」；没有流量配额行就不写这一行）
//	到期：<paidExpiry(PeriodEnd, loc)>（永久的一次性套餐写「永久」）
//
// 多份之间空一行；subs 为空返回 tgNoLiveSub。字节数用 humanBytes。
func formatTrafficReply(subs []subsvc.Summary, loc *time.Location) string {
	if len(subs) == 0 {
		return tgNoLiveSub
	}
	var blocks []string
	for _, sub := range subs {
		var lines []string

		title := "📦 「" + sub.PlanName + "」"
		if sub.Label != nil && strings.TrimSpace(*sub.Label) != "" {
			title += " · " + strings.TrimSpace(*sub.Label)
		}
		lines = append(lines, title)

		// 流量配额
		for _, q := range sub.Quotas {
			if q.Metric == subsvc.MetricTraffic {
				if q.Limit == nil {
					lines = append(lines, "📊 流量：已用 "+humanBytes(q.Consumed)+"（不限量）")
				} else {
					// 剩余 = 上限 + 本期赠送 − 已用（库里的生成列），总量按已用 + 剩余算才含赠送
					total, rem := *q.Limit, *q.Limit-q.Consumed
					if q.Remaining != nil {
						rem = *q.Remaining
						total = q.Consumed + rem
					}
					if rem < 0 {
						rem = 0
					}
					lines = append(lines, "📊 流量：已用 "+humanBytes(q.Consumed)+" / 共 "+humanBytes(total)+"，剩余 "+humanBytes(rem))
				}
				break
			}
		}

		lines = append(lines, "⏰ 到期："+paidExpiry(sub.PeriodEnd, sub.Permanent, loc))
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	return strings.Join(blocks, "\n\n")
}

// handlePrivateMessage 处理私聊：
//
//	start：arg 非空 → 走绑定（s.handleBindMessage(ctx, "/start "+arg, chatID, username)，深链打开就是这条）；
//	       arg 为空 → 已绑定回 boundText，没绑定回 startText
//	traffic → s.trafficReply；sub → s.subReply；unbind → s.unbindReply
//	不是命令（cmd 为空）：像绑定码（parseBindCodeInput 认得）→ 走绑定；不像 → 已绑定回 boundText，没绑定回 tgNotACode
//	其他命令 → helpText
func (s *Service) handlePrivateMessage(ctx context.Context, ex settingssvc.TelegramExtras, chatID int64, username, text string) string {
	cmd, arg := parseBotCommand(text)
	switch cmd {
	case "start":
		if arg != "" {
			return s.handleBindMessage(ctx, "/start "+arg, chatID, username)
		}
		return s.unboundOr(ctx, ex, chatID, startText(ex))
	case "traffic":
		return s.trafficReply(ctx, chatID)
	case "sub":
		return s.subReply(ctx, ex, chatID)
	case "unbind":
		return s.unbindReply(ctx, chatID)
	case "":
		if parseBindCodeInput(text) != "" {
			return s.handleBindMessage(ctx, text, chatID, username)
		}
		return s.unboundOr(ctx, ex, chatID, tgNotACode)
	default:
		return helpText(ex)
	}
}

// unboundOr：这个 chat 已绑定回 boundText，没绑定回 reply；读库失败记 Warn 回 tgTryLater。
// 已绑定的人不该再被要绑定码（发了也只会撞上「已经绑定过了」）。
func (s *Service) unboundOr(ctx context.Context, ex settingssvc.TelegramExtras, chatID int64, reply string) string {
	_, ok, err := s.store.BindingByChatID(ctx, chatID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询 Telegram 绑定失败", zap.Error(err))
		return tgTryLater
	}
	if ok {
		return boundText(ex)
	}
	return reply
}

// accountActive 报告绑定的账号此刻是否 active：停用、封禁的不给用量与订阅链接，也不批准入群（与用户端一致）。
func (s *Service) accountActive(ctx context.Context, userID uuid.UUID) (bool, error) {
	if s.dir == nil {
		return false, errs.Wrap(errs.Internal, fmt.Errorf("notify: Directory 未装配"))
	}
	m, err := s.dir.ActiveUserGroups(ctx, []uuid.UUID{userID})
	if err != nil {
		return false, err
	}
	_, ok := m[userID]
	return ok, nil
}

// trafficReply：BindingByChatID(chatID) 没有 → tgNotBound；有 → SummariesByUsers 取这个用户，只留 State == subsvc.StateLive 的，
// 按 scanSiteLocation 的时区 formatTrafficReply。读失败记 Warn 回 tgTryLater。
func (s *Service) trafficReply(ctx context.Context, chatID int64) string {
	b, ok, err := s.store.BindingByChatID(ctx, chatID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询 Telegram 绑定失败", zap.Error(err))
		return tgTryLater
	}
	if !ok {
		return tgNotBound
	}
	active, err := s.accountActive(ctx, b.UserID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询账号状态失败", zap.Error(err))
		return tgTryLater
	}
	if !active {
		return tgInactive
	}
	if s.summaries == nil {
		return tgTryLater
	}

	summariesMap, err := s.summaries.SummariesByUsers(ctx, []uuid.UUID{b.UserID})
	if err != nil {
		plog.From(ctx).Warn("notify: 读取用户订阅摘要失败", zap.Error(err))
		return tgTryLater
	}

	us := summariesMap[b.UserID]
	var live []subsvc.Summary
	for _, sub := range us.Subscriptions {
		if sub.State == subsvc.StateLive {
			live = append(live, sub)
		}
	}

	loc, err := scanSiteLocation(ctx, s)
	if err != nil {
		plog.From(ctx).Warn("notify: 读取站点时区失败", zap.Error(err))
		return tgTryLater
	}

	return formatTrafficReply(live, loc)
}

// subReply：!ex.SubCommand → tgSubDisabled；没绑定 → tgNotBound；ActiveLinks 为空 → tgNoLiveSub；
// 否则 tgSubHeader + "\n\n" + 链接用空行连接。读失败回 tgTryLater。
func (s *Service) subReply(ctx context.Context, ex settingssvc.TelegramExtras, chatID int64) string {
	if !ex.SubCommand {
		return tgSubDisabled
	}
	if s.links == nil {
		return tgTryLater
	}
	b, ok, err := s.store.BindingByChatID(ctx, chatID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询 Telegram 绑定失败", zap.Error(err))
		return tgTryLater
	}
	if !ok {
		return tgNotBound
	}
	active, err := s.accountActive(ctx, b.UserID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询账号状态失败", zap.Error(err))
		return tgTryLater
	}
	if !active {
		return tgInactive
	}

	links, err := s.links.ActiveLinks(ctx, b.UserID)
	if err != nil {
		plog.From(ctx).Warn("notify: 读取用户有效订阅链接失败", zap.Error(err))
		return tgTryLater
	}
	if len(links) == 0 {
		return tgNoLiveSub
	}

	return tgSubHeader + "\n\n" + strings.Join(links, "\n\n")
}

// unbindReply：没绑定 → tgNotBound；有 → s.unbindTelegram(ctx, b.UserID, &b.UserID, "telegram")，成功 tgUnbound，失败记 Warn 回 tgTryLater。
func (s *Service) unbindReply(ctx context.Context, chatID int64) string {
	b, ok, err := s.store.BindingByChatID(ctx, chatID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询 Telegram 绑定失败", zap.Error(err))
		return tgTryLater
	}
	if !ok {
		return tgNotBound
	}

	if err := s.unbindTelegram(ctx, b.UserID, &b.UserID, "telegram"); err != nil {
		plog.From(ctx).Warn("notify: 解除 Telegram 绑定失败", zap.Error(err))
		return tgTryLater
	}
	return tgUnbound
}

// handleJoinRequest：!ex.JoinReview、ex.UserGroupChatID 为 nil、req.Chat/From 为 nil、或 req.Chat.ID != *ex.UserGroupChatID → 不处理（留给群管理员人工审）。
// 否则 BindingByChatID(req.From.ID)：绑定了、账号 active 且 LivePlanIDs 非空 → ApproveChatJoinRequest，否则 DeclineChatJoinRequest。
// 读库出错只记 Warn、不批也不拒；调 Telegram 失败记 Warn。日志不带 chat id、TG 用户 id。
func (s *Service) handleJoinRequest(ctx context.Context, cfg settingssvc.Telegram, ex settingssvc.TelegramExtras, req *tgChatJoinRequest) {
	if !ex.JoinReview || ex.UserGroupChatID == nil || req == nil || req.Chat == nil || req.From == nil {
		return
	}
	if req.Chat.ID != *ex.UserGroupChatID {
		return
	}
	if s.subs == nil {
		return
	}

	b, ok, err := s.store.BindingByChatID(ctx, req.From.ID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询 Telegram 绑定失败", zap.Error(err))
		return
	}

	approve := false
	if ok {
		active, err := s.accountActive(ctx, b.UserID)
		if err != nil {
			plog.From(ctx).Warn("notify: 查询账号状态失败", zap.Error(err))
			return
		}
		ok = active
	}
	if ok {
		planIDs, err := s.subs.LivePlanIDs(ctx, b.UserID)
		if err != nil {
			plog.From(ctx).Warn("notify: 查询用户生效订阅失败", zap.Error(err))
			return
		}
		if len(planIDs) > 0 {
			approve = true
		}
	}

	if approve {
		if err := s.tg.ApproveChatJoinRequest(ctx, cfg.BotToken, req.Chat.ID, req.From.ID); err != nil {
			plog.From(ctx).Warn("notify: Telegram 批准入群失败", zap.Error(err))
		}
	} else {
		if err := s.tg.DeclineChatJoinRequest(ctx, cfg.BotToken, req.Chat.ID, req.From.ID); err != nil {
			plog.From(ctx).Warn("notify: Telegram 拒绝入群失败", zap.Error(err))
		}
	}
}

// adminReplyReadFailed 是核对管理员回复时读库出错的收尾（已记 Warn）。私聊里这条可能就是对工单提醒的回复，
// 不能再当绑定码处理（会回「请发送绑定码」、回复也丢了）：回一句请稍后再试，并告诉调用方已处理。群组里照旧静默。
func (s *Service) adminReplyReadFailed(ctx context.Context, cfg settingssvc.Telegram, msg *tgWebhookMessage) bool {
	if msg.Chat.Type != "private" {
		return false
	}
	if cfg.BotToken != "" {
		if _, err := s.tg.SendMessage(ctx, cfg.BotToken, msg.Chat.ID, 0, tgAdminReplyRetry); err != nil {
			plog.From(ctx).Warn("notify: 回复工单重试提示失败", zap.Error(err))
		}
	}
	return true
}

// handleAdminReply：依次核对，任何一步不过就返回 false（不回消息、不记内容），调用方照常处理这条消息（读库出错除外，见末行）；
// 对上工单后返回 true（不论回复成败、是不是重推），调用方不再处理。管理员提醒可以发到群组，也可以发到管理员和 bot 的私聊：
//
//	cfg.AdminChatID 非 nil 且等于 msg.Chat.ID；msg.From 非 nil 且不是 bot；正文去空白后非空；
//	BindingByChatID(msg.From.ID) 有绑定；s.admins.IsActiveAdmin(绑定的 user_id) 为真；
//	TicketForMessage(msg.Chat.ID, msg.ReplyToMessage.MessageID) 找得到工单。
//
// 然后在一个事务里先插去重键 tg-admin-reply:<chat_id>:<message_id>（撞键 = Telegram 重推，直接返回），
// 再 s.replier.ReplyAsAdmin(ctx, adminID, ticketID, 正文)：成功往原会话（群组或私聊）回 tgTicketReplied；
// 失败时 errs.As(err) 不为 nil 且 Code 不是 errs.Internal → 回「回复没有成功：」+ e.Message；否则记 Warn 回「回复没有成功，请到后台重试。」。
// 读库出错记 Warn；群组里不回消息，私聊里见 adminReplyReadFailed。
// 私聊里回复的是工单提醒、但这个 TG 没绑账号或绑的不是在职管理员时，不再落到绑定码提示，
// 而是直接说明回复没进工单的原因（rejectAdminReply）；群组里仍静默忽略（群里谁都能回复）。
func (s *Service) handleAdminReply(ctx context.Context, cfg settingssvc.Telegram, msg *tgWebhookMessage) bool {
	if cfg.AdminChatID == nil || msg == nil || msg.Chat == nil || msg.Chat.ID != *cfg.AdminChatID {
		return false
	}
	if msg.From == nil || msg.From.IsBot {
		return false
	}
	body := strings.TrimSpace(msg.Text)
	if body == "" {
		return false
	}
	if msg.ReplyToMessage == nil || msg.MessageID <= 0 {
		return false
	}
	if s.admins == nil || s.replier == nil {
		return false
	}

	b, ok, err := s.store.BindingByChatID(ctx, msg.From.ID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询管理员 Telegram 绑定失败", zap.Error(err))
		return s.adminReplyReadFailed(ctx, cfg, msg)
	}
	if !ok {
		return s.rejectAdminReply(ctx, cfg, msg, tgAdminReplyNotBound)
	}

	isAdmin, err := s.admins.IsActiveAdmin(ctx, b.UserID)
	if err != nil {
		plog.From(ctx).Warn("notify: 校验管理员身份失败", zap.Error(err))
		return s.adminReplyReadFailed(ctx, cfg, msg)
	}
	if !isAdmin {
		return s.rejectAdminReply(ctx, cfg, msg, tgAdminReplyNotAdmin)
	}

	ticketID, ok, err := s.store.TicketForMessage(ctx, msg.Chat.ID, msg.ReplyToMessage.MessageID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询工单消息映射失败", zap.Error(err))
		return s.adminReplyReadFailed(ctx, cfg, msg)
	}
	if !ok {
		return false
	}

	// Telegram 没拿到 2xx 会用同一条消息重推：先在同一事务里插去重键，撞键说明这条已经回过，直接当成功、不再回确认；
	// 回复失败时去重键随事务回滚，下次重推还能重试。support 的 tx.Do 在已有事务里直接加入。
	dup := false
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		ins, err := s.store.InsertEvent(ctx, &model.Event{
			DedupeKey:    fmt.Sprintf("tg-admin-reply:%d:%d", msg.Chat.ID, msg.MessageID),
			UserID:       &b.UserID,
			TemplateCode: tgAdminReplyEvent,
		})
		if err != nil {
			return err
		}
		if !ins {
			dup = true
			return nil
		}
		return s.replier.ReplyAsAdmin(ctx, b.UserID, ticketID, body)
	})
	if err == nil && dup {
		return true
	}
	if err == nil {
		if cfg.BotToken != "" {
			if _, sendErr := s.tg.SendMessage(ctx, cfg.BotToken, msg.Chat.ID, msg.MessageThreadID, tgTicketReplied); sendErr != nil {
				plog.From(ctx).Warn("notify: 回复工单确认消息失败", zap.Error(sendErr))
			}
		}
		return true
	}

	e := errs.As(err)
	var replyText string
	if e != nil && e.Code != errs.Internal {
		replyText = "❌ 回复没有成功：" + e.Message
	} else {
		plog.From(ctx).Warn("notify: 以管理员身份回复工单失败", zap.Error(err))
		replyText = "❌ 回复没有成功，请到后台重试。"
	}

	if cfg.BotToken != "" {
		if _, sendErr := s.tg.SendMessage(ctx, cfg.BotToken, msg.Chat.ID, msg.MessageThreadID, replyText); sendErr != nil {
			plog.From(ctx).Warn("notify: 回复工单错误提示失败", zap.Error(sendErr))
		}
	}
	return true
}

// rejectAdminReply：handleAdminReply 在「没绑定 / 绑的不是在职管理员」时调。只在私聊里、且被回复的确实是工单提醒时
// 回 hint 说明原因并返回 true（不再落到绑定码提示）；群组里、对不上工单返回 false，调用方照旧处理；读库出错见 adminReplyReadFailed。
// 私聊的 chat.id 已核对等于 admin_chat_id，能在这个私聊里发言的只有那个 TG 账号本人。
func (s *Service) rejectAdminReply(ctx context.Context, cfg settingssvc.Telegram, msg *tgWebhookMessage, hint string) bool {
	if msg.Chat.Type != "private" {
		return false
	}
	_, ok, err := s.store.TicketForMessage(ctx, msg.Chat.ID, msg.ReplyToMessage.MessageID)
	if err != nil {
		plog.From(ctx).Warn("notify: 查询工单消息映射失败", zap.Error(err))
		return s.adminReplyReadFailed(ctx, cfg, msg)
	}
	if !ok {
		return false
	}
	if cfg.BotToken != "" {
		if _, sendErr := s.tg.SendMessage(ctx, cfg.BotToken, msg.Chat.ID, msg.MessageThreadID, hint); sendErr != nil {
			plog.From(ctx).Warn("notify: 回复工单未绑定管理员提示失败", zap.Error(sendErr))
		}
	}
	return true
}
