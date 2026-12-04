package service

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestPGMessageRevisions(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx, actx := asUser(ctx, user), e.asAdmin(ctx, admin)
	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	image, err := e.svc.AdminUploadAttachment(actx, tk.ID, ImageUpload{Data: testJPEG(t)})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "原客服回复", AttachmentIDs: []uuid.UUID{image.ID}}); err != nil {
		t.Fatal(err)
	}
	detail, err := e.svc.AdminTicket(actx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	var agentID, userID uuid.UUID
	for _, m := range detail.Messages {
		if m.AuthorKind == AuthorUser {
			userID = m.ID
		}
		if m.AuthorKind == AuthorAgent {
			agentID = m.ID
		}
	}
	edit := MessageMutationInput{TicketID: tk.ID, MessageID: agentID, Body: "修正后的回复", Version: 1}
	if err := e.svc.EditMessage(uctx, edit); errs.As(err).Code != errs.Forbidden {
		t.Fatalf("用户端编辑应拒绝: %v", err)
	}
	bad := edit
	bad.MessageID = userID
	if err := e.svc.EditMessage(actx, bad); !errors.Is(err, ErrMessageNotEditable) {
		t.Fatalf("用户消息应拒绝: %v", err)
	}
	bad = edit
	bad.TicketID = uuid.New()
	if err := e.svc.EditMessage(actx, bad); !errors.Is(err, ErrTicketNotFound) {
		t.Fatalf("跨工单应拒绝: %v", err)
	}
	if err := e.svc.EditMessage(actx, edit); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.EditMessage(actx, edit); !errors.Is(err, ErrMessageVersion) {
		t.Fatalf("旧版本应拒绝: %v", err)
	}
	edit.Version, edit.Body = 2, "再次修正"
	if err := e.svc.EditMessage(actx, edit); err != nil {
		t.Fatal(err)
	}
	customer, err := e.svc.MyTicket(uctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range customer.Messages {
		if m.ID == agentID && (!m.Edited || m.Version != 3 || m.Body != edit.Body) {
			t.Fatalf("编辑状态错误: %+v", m)
		}
	}
	if err := e.svc.WithdrawMessage(actx, MessageWithdrawInput{TicketID: tk.ID, MessageID: agentID, Version: 3}); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.MyAttachment(uctx, tk.ID, image.ID, false)
	mustCode(t, err, errs.NotFound)
	_, err = e.svc.AdminAttachment(actx, tk.ID, image.ID, false)
	mustCode(t, err, errs.NotFound)
	edit.Version = 4
	if err := e.svc.EditMessage(actx, edit); !errors.Is(err, ErrMessageWithdrawn) {
		t.Fatalf("撤回后不能编辑: %v", err)
	}
	customer, err = e.svc.MyTicket(uctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range customer.Messages {
		if m.ID == agentID && (!m.Withdrawn || m.Body != "" || len(m.Attachments) != 0 || m.Version != 4) {
			t.Fatalf("撤回状态错误: %+v", m)
		}
	}
	var original string
	if err := e.row(ctx, `SELECT body FROM ticket_messages WHERE id = ?`, agentID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if original != "原客服回复" {
		t.Fatal("原消息不应修改")
	}
	var audit string
	if err := e.row(ctx, `SELECT string_agg(data::text, E'\n') FROM audit_events WHERE resource_id = ? AND action IN (?, ?)`, tk.ID, ActionMessageEdit, ActionMessageWithdraw).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"原客服回复", "修正后的回复", "再次修正"} {
		if strings.Contains(audit, secret) {
			t.Fatal("审计不能含正文")
		}
	}
	if len(e.notifier.notices) != 1 {
		t.Fatal("编辑与撤回不能重复通知")
	}
}

func TestPGMessageRevisionConcurrent(t *testing.T) {
	e, ctx := newCommittedEnv(t)
	user, admin := e.mkUser(t, ctx, nil), e.mkAdmin(t, ctx, nil)
	tk, err := e.svc.Create(asUser(ctx, user), CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	actx := e.asAdmin(ctx, admin)
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "待编辑"}); err != nil {
		t.Fatal(err)
	}
	var id uuid.UUID
	if err := e.row(ctx, `SELECT id FROM ticket_messages WHERE ticket_id = ? AND author_kind = 'agent'`, tk.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, body := range []string{"并发编辑甲", "并发编辑乙"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- e.svc.EditMessage(actx, MessageMutationInput{TicketID: tk.ID, MessageID: id, Body: body, Version: 1})
		}()
	}
	wg.Wait()
	close(results)
	ok, conflicts := 0, 0
	for err := range results {
		if err == nil {
			ok++
		} else if errors.Is(err, ErrMessageVersion) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if ok != 1 || conflicts != 1 {
		t.Fatalf("成功=%d 冲突=%d", ok, conflicts)
	}
}
