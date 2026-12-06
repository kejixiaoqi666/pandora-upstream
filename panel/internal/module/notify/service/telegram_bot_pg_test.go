package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

func TestBotPrivateCommands(t *testing.T) {
	e := newPG(t)
	dir, _, _ := e.usePorts()
	uid := e.insertTestUser(t, dir)
	tg := &fakeTG{}
	e.svc.tg = tg
	tgbReady(e)

	chatID := int64(88801)

	// 1. 未绑定发 /traffic 回 tgNotBound
	body := tgbWebhookBody("", chatID, "private", "/traffic")
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", body); err != nil {
		t.Fatal(err)
	}
	if txt := tgbLastSentText(t, tg); txt != tgNotBound {
		t.Fatalf("unbound /traffic want %q, got %q", tgNotBound, txt)
	}

	// 已绑定与否决定 /start 和普通文字的回复（12-06 线上：绑好后再发 /start 又要绑定码，发用户 ID 也只回同一句）
	say := func(text string) string {
		t.Helper()
		tg.sent = nil
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", tgbWebhookBody("", chatID, "private", text)); err != nil {
			t.Fatal(err)
		}
		return tgbLastSentText(t, tg)
	}
	// 用户 ID 前 8 位（十六进制，含 0、1）与用户名都不是绑定码
	for text, want := range map[string]string{"/start": tgDefaultStart, "01a1d7ff": tgNotACode, "@someone": tgNotACode} {
		if got := say(text); got != want {
			t.Fatalf("unbound %q want %q, got %q", text, want, got)
		}
	}

	// 2. 绑定账号（码用小写发也认）
	bc, err := e.svc.IssueBindCode(e.ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if got := say(strings.ToLower(bc.Code)); got != tgBindOK {
		t.Fatalf("bind want %q, got %q", tgBindOK, got)
	}

	// 2b. 绑好后：/start、随手发的文字都回「已经绑定」，不再要绑定码；像绑定码的仍走绑定（撞上已绑定）
	for _, text := range []string{"/start", "01a1d7ff", "@someone"} {
		if got := say(text); got != boundText(e.st.tgx) {
			t.Fatalf("bound %q want %q, got %q", text, boundText(e.st.tgx), got)
		}
	}
	if got := say("ABCD2345"); got != tgBindInvalid {
		t.Fatalf("bound code-shaped text want %q, got %q", tgBindInvalid, got)
	}

	// 3. 绑定后发 /traffic，装配 fakeSummaries
	summaries := &fakeSummaries{
		byUser: map[uuid.UUID]subsvc.UserSubscriptions{
			uid: {
				Subscriptions: []subsvc.Summary{
					{
						Subscription: subsvc.Subscription{
							ID:        uuid.New(),
							UserID:    uid,
							PeriodEnd: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
						},
						State:    subsvc.StateLive,
						PlanName: "黄金套餐",
					},
				},
			},
		},
	}
	e.svc.UseSubscriptionSummaries(summaries)

	tg.sent = nil
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", body); err != nil {
		t.Fatal(err)
	}
	if txt := tgbLastSentText(t, tg); !strings.Contains(txt, "「黄金套餐」") {
		t.Fatalf("bound /traffic want plan name, got %q", txt)
	}

	// 4. /sub 关着回 tgSubDisabled
	e.st.tgx = settingssvc.TelegramExtras{SubCommand: false}
	subBody := tgbWebhookBody("", chatID, "private", "/sub")
	tg.sent = nil
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", subBody); err != nil {
		t.Fatal(err)
	}
	if txt := tgbLastSentText(t, tg); txt != tgSubDisabled {
		t.Fatalf("/sub disabled want %q, got %q", tgSubDisabled, txt)
	}

	// 5. /sub 开着回链接
	e.st.tgx = settingssvc.TelegramExtras{SubCommand: true}
	links := &fakeLinks{
		byUser: map[uuid.UUID][]string{
			uid: {"https://example.com/sub/token123456"},
		},
	}
	e.svc.UseSubscribeLinks(links)
	tg.sent = nil
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", subBody); err != nil {
		t.Fatal(err)
	}
	txt := tgbLastSentText(t, tg)
	if !strings.Contains(txt, tgSubHeader) || !strings.Contains(txt, "https://example.com/sub/token123456") {
		t.Fatalf("/sub enabled want links, got %q", txt)
	}

	// 5b. 账号停用：/traffic、/sub 都不给内容
	dir.mu.Lock()
	dir.inactive[uid] = true
	dir.mu.Unlock()
	for _, b := range [][]byte{body, subBody} {
		tg.sent = nil
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", b); err != nil {
			t.Fatal(err)
		}
		if txt := tgbLastSentText(t, tg); txt != tgInactive {
			t.Fatalf("inactive account want %q, got %q", tgInactive, txt)
		}
	}
	dir.mu.Lock()
	dir.inactive[uid] = false
	dir.mu.Unlock()

	// 6. /unbind 解绑
	unbindBody := tgbWebhookBody("", chatID, "private", "/unbind")
	tg.sent = nil
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", unbindBody); err != nil {
		t.Fatal(err)
	}
	if txt := tgbLastSentText(t, tg); txt != tgUnbound {
		t.Fatalf("/unbind want %q, got %q", tgUnbound, txt)
	}
	// 绑定已删除
	_, ok, err := e.repo.Binding(e.ctx, uid)
	if err != nil || ok {
		t.Fatalf("binding should be gone: ok=%v, err=%v", ok, err)
	}
	// 审计 ActorID 是本人、Audience 是 public、data.via = telegram
	var foundUnbound bool
	for _, ev := range e.audit.events {
		if ev.Action == "telegram.unbound" {
			foundUnbound = true
			if ev.ActorID == nil || *ev.ActorID != uid {
				t.Fatalf("audit ActorID want %v, got %v", uid, ev.ActorID)
			}
			if ev.Audience != "public" {
				t.Fatalf("audit Audience want public, got %q", ev.Audience)
			}
			if ev.Data == nil || ev.Data["via"] != "telegram" {
				t.Fatalf("audit Data.via want telegram, got %+v", ev.Data)
			}
		}
	}
	if !foundUnbound {
		t.Fatal("missing telegram.unbound audit event")
	}
}

func TestBotJoinReview(t *testing.T) {
	e := newPG(t)
	dir, _, _ := e.usePorts()
	uid := e.insertTestUser(t, dir)
	tg := &fakeTG{}
	e.svc.tg = tg
	tgbReady(e)

	userGroupChatID := int64(-100123456789)
	e.st.tgx = settingssvc.TelegramExtras{
		JoinReview:      true,
		UserGroupChatID: &userGroupChatID,
	}

	subs := newFakeSubs()
	e.svc.UseSubscriptions(subs)

	applicantTGID := int64(99901)
	joinReqBody := func(chatID, fromID int64) []byte {
		b, _ := json.Marshal(map[string]any{
			"chat_join_request": map[string]any{
				"chat": map[string]any{"id": chatID},
				"from": map[string]any{"id": fromID, "username": "applicant"},
			},
		})
		return b
	}

	// 1. 群不对 → 不调
	wrongGroupBody := joinReqBody(-100999999999, applicantTGID)
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", wrongGroupBody); err != nil {
		t.Fatal(err)
	}
	if len(tg.joins) != 0 {
		t.Fatalf("wrong group should not call joins, got %+v", tg.joins)
	}

	// 2. 群对，但未绑定 → Decline
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", joinReqBody(userGroupChatID, applicantTGID)); err != nil {
		t.Fatal(err)
	}
	if len(tg.joins) != 1 || !tg.joins[0].Decline || tg.joins[0].UserID != applicantTGID {
		t.Fatalf("expected decline for unbound user, got %+v", tg.joins)
	}

	// 3. 绑定了，但无生效订阅 → Decline
	if err := e.repo.InsertBinding(e.ctx, &model.TelegramBinding{UserID: uid, ChatID: applicantTGID, Username: "applicant"}); err != nil {
		t.Fatal(err)
	}
	tg.joins = nil
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", joinReqBody(userGroupChatID, applicantTGID)); err != nil {
		t.Fatal(err)
	}
	if len(tg.joins) != 1 || !tg.joins[0].Decline {
		t.Fatalf("expected decline for user without live subscription, got %+v", tg.joins)
	}

	// 4. 有生效订阅 → Approve
	subs.live[uid] = []uuid.UUID{uuid.New()}
	tg.joins = nil
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", joinReqBody(userGroupChatID, applicantTGID)); err != nil {
		t.Fatal(err)
	}
	if len(tg.joins) != 1 || !tg.joins[0].Approve {
		t.Fatalf("expected approve for user with live subscription, got %+v", tg.joins)
	}

	// 5. 有生效订阅但账号停用 → Decline
	dir.mu.Lock()
	dir.inactive[uid] = true
	dir.mu.Unlock()
	tg.joins = nil
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", joinReqBody(userGroupChatID, applicantTGID)); err != nil {
		t.Fatal(err)
	}
	if len(tg.joins) != 1 || !tg.joins[0].Decline {
		t.Fatalf("expected decline for inactive account, got %+v", tg.joins)
	}
}

func TestBotAdminReply(t *testing.T) {
	e := newPG(t)
	dir, _, _ := e.usePorts()
	adminUID := e.insertTestUser(t, dir)
	tg := &fakeTG{}
	e.svc.tg = tg
	tgbReady(e)

	adminChatID := int64(-100888888888)
	e.st.tg.AdminChatID = &adminChatID

	adminTGID := int64(77701)
	if err := e.repo.InsertBinding(e.ctx, &model.TelegramBinding{UserID: adminUID, ChatID: adminTGID, Username: "admin_user"}); err != nil {
		t.Fatal(err)
	}

	fakeA := &fakeAdmins{active: map[uuid.UUID]bool{adminUID: true}}
	e.svc.UseAdmins(fakeA)

	fakeR := &fakeReplier{}
	e.svc.UseTicketReplier(fakeR)

	ticketID := e.insertTestTicket(t, e.insertTestUser(t, dir))
	targetMsgID := int64(555)
	if err := e.repo.InsertTicketMessage(e.ctx, &model.TelegramTicketMessage{
		ChatID:    adminChatID,
		MessageID: targetMsgID,
		TicketID:  ticketID,
	}); err != nil {
		t.Fatal(err)
	}

	// 每次调用用新的 message_id（同一条消息重推的去重见第 6 步）
	nextMsgID := int64(9000)
	adminReplyBody := func(chatID, fromID, replyToMsgID int64, text string, isBot bool) []byte {
		nextMsgID++
		msg := map[string]any{
			"message_id": nextMsgID,
			"chat":       map[string]any{"id": chatID, "type": "supergroup"},
			"from":       map[string]any{"id": fromID, "is_bot": isBot, "username": "sender"},
			"text":       text,
		}
		if replyToMsgID > 0 {
			msg["reply_to_message"] = map[string]any{"message_id": replyToMsgID}
		}
		b, _ := json.Marshal(map[string]any{"message": msg})
		return b
	}

	// 1. 群不对 → 不回复、不发消息
	wrongChatBody := adminReplyBody(-100999999999, adminTGID, targetMsgID, "回复一下", false)
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", wrongChatBody); err != nil {
		t.Fatal(err)
	}
	if len(fakeR.replies) != 0 || len(tg.sent) != 0 {
		t.Fatal("wrong chat should be ignored")
	}

	// 2. 不是管理员 → 不回复、不发消息
	fakeA.active[adminUID] = false
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", adminReplyBody(adminChatID, adminTGID, targetMsgID, "回复一下", false)); err != nil {
		t.Fatal(err)
	}
	if len(fakeR.replies) != 0 || len(tg.sent) != 0 {
		t.Fatal("non-admin should be ignored")
	}
	fakeA.active[adminUID] = true

	// 3. 没有映射（回复了非工单提醒的消息） → 不回复、不发消息
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", adminReplyBody(adminChatID, adminTGID, 99999, "回复一下", false)); err != nil {
		t.Fatal(err)
	}
	if len(fakeR.replies) != 0 || len(tg.sent) != 0 {
		t.Fatal("non-mapped message should be ignored")
	}

	// 4. 一切正确 → 成功回复工单，群里收到 tgTicketReplied
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", adminReplyBody(adminChatID, adminTGID, targetMsgID, "这个问题已经修复了", false)); err != nil {
		t.Fatal(err)
	}
	if len(fakeR.replies) != 1 {
		t.Fatalf("expected 1 reply, got %d", len(fakeR.replies))
	}
	r := fakeR.replies[0]
	if r.AdminID != adminUID || r.TicketID != ticketID || r.Body != "这个问题已经修复了" {
		t.Fatalf("reply mismatch: %+v", r)
	}
	if txt := tgbLastSentText(t, tg); txt != tgTicketReplied {
		t.Fatalf("expected confirmation message %q, got %q", tgTicketReplied, txt)
	}

	// 5. replier 返回业务错误（非 internal） → 群里回「回复没有成功：...」
	fakeR.err = errs.Newf(errs.Conflict, "工单已关闭")
	tg.sent = nil
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", adminReplyBody(adminChatID, adminTGID, targetMsgID, "继续回复", false)); err != nil {
		t.Fatal(err)
	}
	if txt := tgbLastSentText(t, tg); txt != "❌ 回复没有成功：工单已关闭" {
		t.Fatalf("expected error message with reason, got %q", txt)
	}

	// 6. Telegram 重推同一条消息（同 chat_id、message_id）：只回复一次，第二次不再调 replier、不再回确认
	fakeR.err = nil
	fakeR.replies = nil
	tg.sent = nil
	dupBody := adminReplyBody(adminChatID, adminTGID, targetMsgID, "重推的回复", false)
	for i := 0; i < 2; i++ {
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", dupBody); err != nil {
			t.Fatal(err)
		}
	}
	if len(fakeR.replies) != 1 {
		t.Fatalf("duplicate push should reply once, got %d", len(fakeR.replies))
	}
	if len(tg.sent) != 1 || tg.sent[0].Text != tgTicketReplied {
		t.Fatalf("duplicate push should confirm once, got %+v", tg.sent)
	}
	var n int64
	if err := e.scan(e.ctx, &n,
		`SELECT count(*) FROM notification_events WHERE dedupe_key = ?`,
		fmt.Sprintf("tg-admin-reply:%d:%d", adminChatID, nextMsgID),
	); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("dedupe events %d", n)
	}

	// 7. 管理员在私聊里 /unbind：审计记 admin
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", tgbWebhookBody("", adminTGID, "private", "/unbind")); err != nil {
		t.Fatal(err)
	}
	var adminUnbound bool
	for _, ev := range e.audit.events {
		if ev.Action == "telegram.unbound" && ev.ActorID != nil && *ev.ActorID == adminUID {
			adminUnbound = true
			if ev.Audience != "admin" {
				t.Fatalf("admin unbind audit Audience want admin, got %q", ev.Audience)
			}
		}
	}
	if !adminUnbound {
		t.Fatal("missing admin telegram.unbound audit event")
	}
}

// 管理员提醒发到管理员和 bot 的私聊（admin_chat_id 是正数，即管理员自己的 TG id）时，
// 在私聊里回复工单提醒要进工单；对不上工单的私聊消息照旧按私聊处理（当绑定码），不再是管理员的直接说明原因。
func TestBotAdminReplyPrivateChat(t *testing.T) {
	e := newPG(t)
	dir, _, _ := e.usePorts()
	adminUID := e.insertTestUser(t, dir)
	tg := &fakeTG{}
	e.svc.tg = tg
	tgbReady(e)

	adminTGID := int64(77702)
	e.st.tg.AdminChatID = &adminTGID
	if err := e.repo.InsertBinding(e.ctx, &model.TelegramBinding{UserID: adminUID, ChatID: adminTGID, Username: "admin_user"}); err != nil {
		t.Fatal(err)
	}
	fakeA := &fakeAdmins{active: map[uuid.UUID]bool{adminUID: true}}
	e.svc.UseAdmins(fakeA)
	fakeR := &fakeReplier{}
	e.svc.UseTicketReplier(fakeR)

	ticketID := e.insertTestTicket(t, e.insertTestUser(t, dir))
	targetMsgID := int64(555)
	if err := e.repo.InsertTicketMessage(e.ctx, &model.TelegramTicketMessage{ChatID: adminTGID, MessageID: targetMsgID, TicketID: ticketID}); err != nil {
		t.Fatal(err)
	}
	privateReply := func(msgID, replyTo int64, text string) []byte {
		b, _ := json.Marshal(map[string]any{"message": map[string]any{
			"message_id":       msgID,
			"chat":             map[string]any{"id": adminTGID, "type": "private"},
			"from":             map[string]any{"id": adminTGID, "is_bot": false, "username": "admin_user"},
			"text":             text,
			"reply_to_message": map[string]any{"message_id": replyTo},
		}})
		return b
	}
	send := func(body []byte) {
		t.Helper()
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", body); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 回复工单提醒 → 进工单，私聊里收到确认（不是绑定码的提示）
	send(privateReply(9101, targetMsgID, "麻烦把客户端版本发一下"))
	if len(fakeR.replies) != 1 || fakeR.replies[0].AdminID != adminUID || fakeR.replies[0].TicketID != ticketID || fakeR.replies[0].Body != "麻烦把客户端版本发一下" {
		t.Fatalf("私聊里回复工单提醒应进工单：%+v", fakeR.replies)
	}
	if txt := tgbLastSentText(t, tg); txt != tgTicketReplied {
		t.Fatalf("应回确认 %q，实际 %q", tgTicketReplied, txt)
	}

	// 2. Telegram 重推同一条：不再回复工单，也不掉进绑定码处理（不再发任何消息）
	sent := len(tg.sent)
	send(privateReply(9101, targetMsgID, "麻烦把客户端版本发一下"))
	if len(fakeR.replies) != 1 || len(tg.sent) != sent {
		t.Fatalf("重推应静默：replies=%d sent=%d→%d", len(fakeR.replies), sent, len(tg.sent))
	}

	// 3. 回复的不是工单提醒 → 不进工单，照旧按私聊回绑定提示
	send(privateReply(9102, 999, "随便说一句"))
	if len(fakeR.replies) != 1 {
		t.Fatalf("对不上工单不该回复工单：%d", len(fakeR.replies))
	}
	if txt := tgbLastSentText(t, tg); txt != boundText(e.st.tgx) {
		t.Fatalf("对不上工单应按私聊回 %q，实际 %q", boundText(e.st.tgx), txt)
	}

	// 每一步之后私聊里应正好多一条回话，且是 want
	expectOneReply := func(step, want string) {
		t.Helper()
		if len(tg.sent) != sent+1 || tgbLastSentText(t, tg) != want {
			t.Fatalf("%s：应只多回一句 %q，实际 sent=%d→%d last=%q", step, want, sent, len(tg.sent), tgbLastSentText(t, tg))
		}
		sent = len(tg.sent)
	}
	sent = len(tg.sent)

	// 4. 不再是管理员 → 不进工单，直接说明原因（不再落到绑定码提示）
	fakeA.active[adminUID] = false
	send(privateReply(9103, targetMsgID, "再补一句"))
	if len(fakeR.replies) != 1 {
		t.Fatalf("不是管理员不该进工单：%d", len(fakeR.replies))
	}
	expectOneReply("不是管理员", tgAdminReplyNotAdmin)
	fakeA.active[adminUID] = true

	// 5. 以 / 开头的是命令：回复在工单提醒上也照常按命令处理，不进工单
	send(privateReply(9104, targetMsgID, "/start"))
	if len(fakeR.replies) != 1 {
		t.Fatalf("命令不该进工单：%d", len(fakeR.replies))
	}
	expectOneReply("命令", boundText(e.st.tgx))

	// 6. 回复工单失败 → 私聊里说明原因，不掉进绑定码
	fakeR.err = errs.Newf(errs.Conflict, "工单已关闭")
	send(privateReply(9105, targetMsgID, "继续回复"))
	expectOneReply("回复失败", "❌ 回复没有成功：工单已关闭")
	fakeR.err = nil

	// 7. 核对时读库出错（这里是查管理员身份）→ 私聊里请管理员稍后再试，不掉进绑定码，也不进工单
	fakeA.err = errors.New("db down")
	replies := len(fakeR.replies)
	send(privateReply(9106, targetMsgID, "读库出错时的回复"))
	if len(fakeR.replies) != replies {
		t.Fatalf("读库出错不该进工单：%d", len(fakeR.replies))
	}
	expectOneReply("读库出错", tgAdminReplyRetry)
}

// 管理员私聊里回复工单提醒，但这个 TG 没绑账号或绑的不是管理员：直接说明原因，不回工单，也不再要绑定码。
func TestBotAdminReplyPrivateChatNotAdmin(t *testing.T) {
	e := newPG(t)
	dir, _, _ := e.usePorts()
	plainUID := e.insertTestUser(t, dir)
	tg := &fakeTG{}
	e.svc.tg = tg
	tgbReady(e)

	adminTGID := int64(77703)
	e.st.tg.AdminChatID = &adminTGID
	e.svc.UseAdmins(&fakeAdmins{active: map[uuid.UUID]bool{}})
	fakeR := &fakeReplier{}
	e.svc.UseTicketReplier(fakeR)

	ticketID := e.insertTestTicket(t, e.insertTestUser(t, dir))
	if err := e.repo.InsertTicketMessage(e.ctx, &model.TelegramTicketMessage{ChatID: adminTGID, MessageID: 556, TicketID: ticketID}); err != nil {
		t.Fatal(err)
	}
	privateReply := func(msgID, replyTo int64, text string) []byte {
		b, _ := json.Marshal(map[string]any{"message": map[string]any{
			"message_id":       msgID,
			"chat":             map[string]any{"id": adminTGID, "type": "private"},
			"from":             map[string]any{"id": adminTGID, "is_bot": false, "username": "admin_user"},
			"text":             text,
			"reply_to_message": map[string]any{"message_id": replyTo},
		}})
		return b
	}

	// 没绑定 → 提示去后台绑管理员
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", privateReply(9201, 556, "稍等我排查一下")); err != nil {
		t.Fatal(err)
	}
	if txt := tgbLastSentText(t, tg); txt != tgAdminReplyNotBound {
		t.Fatalf("expected %q, got %q", tgAdminReplyNotBound, txt)
	}

	// 绑的是普通用户 → 提示先 /unbind 再绑管理员
	if err := e.repo.InsertBinding(e.ctx, &model.TelegramBinding{UserID: plainUID, ChatID: adminTGID, Username: "admin_user"}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", privateReply(9202, 556, "稍等我排查一下")); err != nil {
		t.Fatal(err)
	}
	if txt := tgbLastSentText(t, tg); txt != tgAdminReplyNotAdmin {
		t.Fatalf("expected %q, got %q", tgAdminReplyNotAdmin, txt)
	}
	if len(fakeR.replies) != 0 {
		t.Fatalf("non-admin reply must not reply ticket, got %+v", fakeR.replies)
	}

	// 回复的不是工单提醒 → 照旧按普通私聊
	if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", privateReply(9203, 999, "随便说一句")); err != nil {
		t.Fatal(err)
	}
	if txt := tgbLastSentText(t, tg); txt != boundText(e.st.tgx) {
		t.Fatalf("expected %q, got %q", boundText(e.st.tgx), txt)
	}
}
