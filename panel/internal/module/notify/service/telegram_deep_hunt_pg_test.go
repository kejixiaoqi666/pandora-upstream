package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	"github.com/aegispanel/aegis/internal/module/notify/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// TestTelegramWebhookDeepHunt 覆盖任务卡第 3 块 Telegram webhook 安全边界：
// 1. Secret header 校验（关闭、未配置 secret、错误 secret 均回 401）；
// 2. 重放旧 update_id（例如旧的 /unbind 重放不得把用户后来重新绑定的账号解绑）；
// 3. 伪造 reply_to_message（普通用户/未绑定用户/被停权管理员/错误会话/伪造 message_id）不得往他人工单插回复；
// 4. 8 路并发核销同一个绑定码：严格只成功 1 次、仅生成 1 条绑定记录、绑定码被标为已用。
func TestTelegramWebhookDeepHunt(t *testing.T) {
	e := newPG(t)
	dir, _, _ := e.usePorts()
	tg := &fakeTG{}
	e.svc.tg = tg
	tgbReady(e)

	// ---- 1) Secret 校验 ----
	t.Run("SecretHeaderChecks", func(t *testing.T) {
		payload := []byte(`{"update_id":1001,"message":{"message_id":1,"chat":{"id":70001,"type":"private"},"from":{"id":70001},"text":"/start"}}`)

		// 错误 secret -> 401
		if err := e.svc.HandleTelegramUpdate(e.ctx, "wrong-secret", payload); errs.As(err) == nil || errs.As(err).Code != errs.Unauthorized {
			t.Fatalf("wrong secret want 401, got %v", err)
		}
		// 空 secret -> 401
		if err := e.svc.HandleTelegramUpdate(e.ctx, "", payload); errs.As(err) == nil || errs.As(err).Code != errs.Unauthorized {
			t.Fatalf("empty secret want 401, got %v", err)
		}
		// 服务端未配置 WebhookSecret -> 即使请求也传空串也必须 401
		origSecret := e.st.tg.WebhookSecret
		e.st.tg.WebhookSecret = ""
		if err := e.svc.HandleTelegramUpdate(e.ctx, "", payload); errs.As(err) == nil || errs.As(err).Code != errs.Unauthorized {
			t.Fatalf("unconfigured server secret want 401, got %v", err)
		}
		e.st.tg.WebhookSecret = origSecret
	})

	// ---- 2) 旧 update_id 重放不得重复生效 ----
	t.Run("ReplayOldUpdateIDBlocked", func(t *testing.T) {
		uid := e.insertTestUser(t, dir)
		chatID := int64(71001)

		bc1, err := e.svc.IssueBindCode(e.ctx, uid)
		if err != nil {
			t.Fatal(err)
		}
		bindBody1, _ := json.Marshal(map[string]any{
			"update_id": 770001,
			"message": map[string]any{
				"message_id": 10,
				"chat":       map[string]any{"id": chatID, "type": "private"},
				"from":       map[string]any{"id": chatID, "username": "replayuser"},
				"text":       bc1.Code,
			},
		})
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", bindBody1); err != nil {
			t.Fatal(err)
		}

		// 用户发 /unbind（update_id = 770002）解除绑定
		unbindBody, _ := json.Marshal(map[string]any{
			"update_id": 770002,
			"message": map[string]any{
				"message_id": 11,
				"chat":       map[string]any{"id": chatID, "type": "private"},
				"from":       map[string]any{"id": chatID, "username": "replayuser"},
				"text":       "/unbind",
			},
		})
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", unbindBody); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := e.repo.Binding(e.ctx, uid); err != nil || ok {
			t.Fatalf("expected unbound after /unbind, ok=%v err=%v", ok, err)
		}

		// 用户之后重新绑定（新 update_id = 770003）
		bc2, err := e.svc.IssueBindCode(e.ctx, uid)
		if err != nil {
			t.Fatal(err)
		}
		bindBody2, _ := json.Marshal(map[string]any{
			"update_id": 770003,
			"message": map[string]any{
				"message_id": 12,
				"chat":       map[string]any{"id": chatID, "type": "private"},
				"from":       map[string]any{"id": chatID, "username": "replayuser"},
				"text":       bc2.Code,
			},
		})
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", bindBody2); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := e.repo.Binding(e.ctx, uid); err != nil || !ok {
			t.Fatalf("expected re-bound, ok=%v err=%v", ok, err)
		}

		// 重放旧的 /unbind（update_id = 770002）：不得把新绑定再次解绑
		tg.sent = nil
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", unbindBody); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := e.repo.Binding(e.ctx, uid); err != nil || !ok {
			t.Fatalf("replayed old update_id=770002 unexpectedly unbound re-bound user! ok=%v err=%v", ok, err)
		}
	})

	// ---- 3) 伪造 reply_to_message 跨用户插工单回复 ----
	t.Run("ForgedReplyToMessageCannotInjectOtherTicket", func(t *testing.T) {
		victimUID := e.insertTestUser(t, dir)
		attackerUID := e.insertTestUser(t, dir)
		adminUID := e.insertTestUser(t, dir)

		ticketID := e.insertTestTicket(t, victimUID)
		adminChatID := int64(-10088001)
		e.st.tg.AdminChatID = &adminChatID

		fakeA := &fakeAdmins{active: map[uuid.UUID]bool{adminUID: true}}
		fakeR := &fakeReplier{}
		e.svc.UseAdmins(fakeA)
		e.svc.UseTicketReplier(fakeR)

		// 绑定普通攻击者与管理员
		attackerTG := int64(72001)
		adminTG := int64(72002)
		if err := e.repo.InsertBinding(e.ctx, &model.TelegramBinding{UserID: attackerUID, ChatID: attackerTG, Username: "atk"}); err != nil {
			t.Fatal(err)
		}
		if err := e.repo.InsertBinding(e.ctx, &model.TelegramBinding{UserID: adminUID, ChatID: adminTG, Username: "adm"}); err != nil {
			t.Fatal(err)
		}
		// 群里针对受害者工单的通知消息 ID = 555
		const ticketMsgID int64 = 555
		if err := e.repo.InsertTicketMessage(e.ctx, &model.TelegramTicketMessage{ChatID: adminChatID, MessageID: ticketMsgID, TicketID: ticketID}); err != nil {
			t.Fatal(err)
		}

		// 3a) 普通用户私聊伪造 reply_to_message.message_id = 555
		forgedPrivate, _ := json.Marshal(map[string]any{
			"update_id": 780001,
			"message": map[string]any{
				"message_id":       901,
				"chat":             map[string]any{"id": attackerTG, "type": "private"},
				"from":             map[string]any{"id": attackerTG},
				"text":             "伪造私聊插入受害者工单",
				"reply_to_message": map[string]any{"message_id": ticketMsgID},
			},
		})
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", forgedPrivate); err != nil {
			t.Fatal(err)
		}

		// 3b) 普通用户在管理员群里回复 message_id = 555
		forgedGroupNonAdmin, _ := json.Marshal(map[string]any{
			"update_id": 780002,
			"message": map[string]any{
				"message_id":       902,
				"chat":             map[string]any{"id": adminChatID, "type": "supergroup"},
				"from":             map[string]any{"id": attackerTG},
				"text":             "普通用户在群里插入受害者工单",
				"reply_to_message": map[string]any{"message_id": ticketMsgID},
			},
		})
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", forgedGroupNonAdmin); err != nil {
			t.Fatal(err)
		}

		// 3c) 未绑定 TG 成员在管理员群里回复 message_id = 555
		forgedUnbound, _ := json.Marshal(map[string]any{
			"update_id": 780003,
			"message": map[string]any{
				"message_id":       903,
				"chat":             map[string]any{"id": adminChatID, "type": "supergroup"},
				"from":             map[string]any{"id": int64(72999)},
				"text":             "未绑定成员插入受害者工单",
				"reply_to_message": map[string]any{"message_id": ticketMsgID},
			},
		})
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", forgedUnbound); err != nil {
			t.Fatal(err)
		}

		// 3d) 已停权管理员在管理员群里回复 message_id = 555
		fakeA.active[adminUID] = false
		forgedRevokedAdmin, _ := json.Marshal(map[string]any{
			"update_id": 780004,
			"message": map[string]any{
				"message_id":       904,
				"chat":             map[string]any{"id": adminChatID, "type": "supergroup"},
				"from":             map[string]any{"id": adminTG},
				"text":             "停权管理员插入受害者工单",
				"reply_to_message": map[string]any{"message_id": ticketMsgID},
			},
		})
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", forgedRevokedAdmin); err != nil {
			t.Fatal(err)
		}

		// 3e) Bot 身份伪造回复（from.is_bot=true）
		fakeA.active[adminUID] = true
		forgedBot, _ := json.Marshal(map[string]any{
			"update_id": 780005,
			"message": map[string]any{
				"message_id":       905,
				"chat":             map[string]any{"id": adminChatID, "type": "supergroup"},
				"from":             map[string]any{"id": adminTG, "is_bot": true},
				"text":             "Bot 伪造管理员回复",
				"reply_to_message": map[string]any{"message_id": ticketMsgID},
			},
		})
		if err := e.svc.HandleTelegramUpdate(e.ctx, "whsec", forgedBot); err != nil {
			t.Fatal(err)
		}

		if len(fakeR.replies) != 0 {
			t.Fatalf("forged reply_to_message injected %d reply(ies) into victim ticket: %+v", len(fakeR.replies), fakeR.replies)
		}
	})

	// ---- 4) 绑定码 8 路并发核销（独立真实事务竞争） ----
	t.Run("ConcurrentBindCodeRedemption", func(t *testing.T) {
		d := testkit.DB(t)
		r := repo.New(d)
		st := &fakeSettings{
			mail: configuredMail(),
			site: settingssvc.Site{Name: "测试站"},
			tg:   settingssvc.Telegram{Enabled: true, BotUsername: "race_bot", BotToken: "1:tok", WebhookSecret: "whsec"},
		}
		svc, err := newService(r, tx.NewManager(d), testKeys(t), st, &fakeAudit{}, &fakeQueue{}, &fakeSender{})
		if err != nil {
			t.Fatal(err)
		}
		svc.tg = &fakeTG{}
		uid := uuid.Must(uuid.NewV7())
		email := "tg-race-" + uid.String()[:8] + "@example.test"
		if err := d.Conn(context.Background()).Exec(`INSERT INTO users (id, email) VALUES (?, ?)`, uid, email).Error; err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = d.Conn(context.Background()).Exec(`DELETE FROM telegram_bind_codes WHERE user_id = ?`, uid).Error
			_ = d.Conn(context.Background()).Exec(`DELETE FROM telegram_bindings WHERE user_id = ?`, uid).Error
			_ = d.Conn(context.Background()).Exec(`DELETE FROM users WHERE id = ?`, uid).Error
		})

		bc, err := svc.IssueBindCode(context.Background(), uid)
		if err != nil {
			t.Fatal(err)
		}

		const workers = 8
		start := make(chan struct{})
		var wg sync.WaitGroup
		var okCount atomic.Int64
		for i := range workers {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				chatID := int64(85000 + i)
				reply := svc.handleBindMessage(context.Background(), bc.Code, chatID, fmt.Sprintf("u%d", i))
				if reply == tgBindOK {
					okCount.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()

		if okCount.Load() != 1 {
			t.Fatalf("expected exactly 1 concurrent bind winner, got %d", okCount.Load())
		}
		var nBind int64
		if err := d.Conn(context.Background()).Raw(`SELECT count(*) FROM telegram_bindings WHERE user_id = ?`, uid).Scan(&nBind).Error; err != nil {
			t.Fatal(err)
		}
		if nBind != 1 {
			t.Fatalf("expected 1 telegram_bindings row, got %d", nBind)
		}
		var unused int64
		if err := d.Conn(context.Background()).Raw(`SELECT count(*) FROM telegram_bind_codes WHERE user_id = ? AND used_at IS NULL`, uid).Scan(&unused).Error; err != nil {
			t.Fatal(err)
		}
		if unused != 0 {
			t.Fatalf("expected bind code marked used, found %d unused", unused)
		}
	})
}
