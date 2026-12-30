package service

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestCreateTicketDefaultsAndSLA(t *testing.T) {
	e, ctx := newEnv(t)
	name := "用户端用户"
	user := e.mkUser(t, ctx, &name)
	uctx := asUser(ctx, user)

	body := "首行当标题\n" + createBody("")
	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if tk.Subject != "首行当标题" || tk.Category != "other" || tk.Priority != PriorityNormal || tk.Status != StatusOpen {
		t.Fatalf("字段不对: %+v", tk)
	}
	if tk.MessageCount != 1 || tk.RelatedOrder != nil {
		t.Fatal("计数与订单")
	}

	var msgCnt int
	if err := e.row(ctx, `SELECT count(*) FROM ticket_messages WHERE ticket_id = ? AND author_kind = 'user'`, tk.ID).Scan(&msgCnt); err != nil {
		t.Fatal(err)
	}
	if msgCnt != 1 {
		t.Fatal("应有一条用户消息")
	}

	var slaDue time.Time
	if err := e.row(ctx, `SELECT sla_first_response_due FROM tickets WHERE id = ?`, tk.ID).Scan(&slaDue); err != nil {
		t.Fatal(err)
	}
	want := tk.CreatedAt.Add(12 * time.Hour)
	if d := slaDue.Sub(want); d < -time.Second || d > time.Second {
		t.Fatalf("SLA 首次响应应为建单+12h，差 %v", d)
	}

	billing, err := e.svc.Create(uctx, CreateInput{Body: createBody("billing"), Category: "billing"})
	if err != nil {
		t.Fatal(err)
	}
	if billing.Priority != PriorityHigh {
		t.Fatalf("billing 应为 high，得到 %s", billing.Priority)
	}

	// 分类必选：不带分类建单回 422 fields.category，不落库。
	_, err = e.svc.Create(uctx, CreateInput{Body: createBody("nocat")})
	mustValidationField(t, err, "category")
}

// TestTicketCategoryCheckPG 证明库里的 CHECK 只收五类（迁移 00145）：旧代号直接写库被拒。
func TestTicketCategoryCheckPG(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	tk, err := e.svc.Create(asUser(ctx, user), CreateInput{Category: "connect", Body: createBody("chk")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `SAVEPOINT cat_chk`); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE tickets SET category = 'general' WHERE id = ?`, tk.ID); err == nil || !strings.Contains(err.Error(), "tickets_category_check") {
		t.Fatalf("旧分类 general 应被 tickets_category_check 拒绝，得到 %v", err)
	}
	if err := e.exec(ctx, `ROLLBACK TO SAVEPOINT cat_chk`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"slow", "billing", "traffic", "other"} {
		if err := e.exec(ctx, `UPDATE tickets SET category = ? WHERE id = ?`, c, tk.ID); err != nil {
			t.Fatalf("%s 应能写入: %v", c, err)
		}
	}
}

func TestCreateOpenLimitAndClose(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	uctx := asUser(ctx, user)

	for i := 0; i < settingssvc.DefaultSupportMaxOpenTickets; i++ {
		_, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody(randHex(4))})
		if err != nil {
			t.Fatalf("第 %d 张: %v", i+1, err)
		}
	}
	_, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("sixth")})
	mustCode(t, err, errs.Conflict)

	list, err := e.svc.MyTickets(uctx)
	if err != nil || len(list) != settingssvc.DefaultSupportMaxOpenTickets {
		t.Fatalf("应有 %d 张未结，得到 %d err=%v", settingssvc.DefaultSupportMaxOpenTickets, len(list), err)
	}
	if err := e.svc.UserClose(uctx, list[0].ID, nil); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("after-close")})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCreateOpenLimitFollowsSettings(t *testing.T) {
	e, ctx := newEnv(t)
	rules := &fakeRules{rules: settingssvc.SupportRules{MaxOpenTickets: 2}}
	e.svc.UseSettings(rules)
	user := e.mkUser(t, ctx, nil)
	uctx := asUser(ctx, user)

	for i := 0; i < 2; i++ {
		_, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody(randHex(4))})
		if err != nil {
			t.Fatalf("第 %d 张: %v", i+1, err)
		}
	}
	_, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("third")})
	mustCode(t, err, errs.Conflict)
	if !strings.Contains(err.Error(), "2 个进行中的工单") {
		t.Fatalf("期望文案含 2 个进行中的工单，得到 %v", err)
	}

	rules.rules.MaxOpenTickets = 3
	_, err = e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("third-ok")})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCreateOrderNotOwned(t *testing.T) {
	e, ctx := newEnv(t)
	owner := e.mkUser(t, ctx, nil)
	other := e.mkUser(t, ctx, nil)
	oid := uuid.New()
	e.orders.orders[oid] = struct {
		owner uuid.UUID
		no    string
	}{owner: owner, no: "ORD-1"}

	_, err := e.svc.Create(asUser(ctx, other), CreateInput{
		Category: "other", Body: createBody(""), OrderID: &oid,
	})
	ve := errs.As(err)
	if ve == nil || ve.Code != errs.ValidationFailed || ve.Fields["order_id"] == "" {
		t.Fatalf("期望 order_id 422，得到 %v", err)
	}
}

func TestMyTicketsIsolation(t *testing.T) {
	e, ctx := newEnv(t)
	u1 := e.mkUser(t, ctx, nil)
	u2 := e.mkUser(t, ctx, nil)
	tk, err := e.svc.Create(asUser(ctx, u1), CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}

	mine, err := e.svc.MyTickets(asUser(ctx, u1))
	if err != nil || len(mine) != 1 || mine[0].ID != tk.ID {
		t.Fatalf("u1 应看到自己的工单: %v %d", err, len(mine))
	}
	other, err := e.svc.MyTickets(asUser(ctx, u2))
	if err != nil || len(other) != 0 {
		t.Fatalf("u2 应为空: %v len=%d", err, len(other))
	}
	_, err = e.svc.MyTicket(asUser(ctx, u2), tk.ID)
	mustCode(t, err, errs.NotFound)
	if len(e.notifier.seen) != 0 {
		t.Fatalf("看不到的工单不该标已读: %+v", e.notifier.seen)
	}
	// 提单人看过自己的工单：先取本人这张工单的未读站内信，看完只把取到的那几条交给 notify 标已读
	note := uuid.New()
	e.notifier.unseen = map[ReplySeen][]uuid.UUID{{UserID: u1, TicketID: tk.ID}: {note}}
	if _, err := e.svc.MyTicket(asUser(ctx, u1), tk.ID); err != nil {
		t.Fatal(err)
	}
	if len(e.notifier.seen) != 1 || e.notifier.seen[0] != (ReplySeen{UserID: u1, TicketID: tk.ID}) {
		t.Fatalf("看工单应按本人与这张工单取一次未读: %+v", e.notifier.seen)
	}
	if len(e.notifier.marked) != 1 || len(e.notifier.marked[0]) != 1 || e.notifier.marked[0][0] != note {
		t.Fatalf("只该标看之前取到的那条: %+v", e.notifier.marked)
	}
}

func TestCustomerAuthorNames(t *testing.T) {
	e, ctx := newEnv(t)
	userName := "提单人"
	user := e.mkUser(t, ctx, &userName)
	adminName := "客服甲"
	admin := e.mkAdmin(t, ctx, &adminName)

	tk, err := e.svc.Create(asUser(ctx, user), CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	actx := e.asAdmin(ctx, admin)
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "公开回复内容"}); err != nil {
		t.Fatal(err)
	}

	detail, err := e.svc.MyTicket(asUser(ctx, user), tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range detail.Messages {
		if m.AuthorKind == AuthorAgent && m.AuthorName != nil {
			t.Fatal("客服消息 AuthorName 应为 nil")
		}
		if m.AuthorKind == AuthorUser {
			if m.AuthorName == nil || *m.AuthorName != userName {
				t.Fatalf("用户消息应带显示名 %q", userName)
			}
		}
	}

	list, err := e.svc.MyTickets(asUser(ctx, user))
	if err != nil {
		t.Fatal(err)
	}
	if list[0].MessageCount != 2 {
		t.Fatalf("MessageCount 期望 2 得到 %d", list[0].MessageCount)
	}
	if list[0].LastMessageAuthorKind != AuthorAgent {
		t.Fatalf("客服回复后最后作者应为 agent，得到 %q", list[0].LastMessageAuthorKind)
	}
	if err := e.svc.UserReply(asUser(ctx, user), tk.ID, "用户又补充一句", nil, nil); err != nil {
		t.Fatal(err)
	}
	if list, err = e.svc.MyTickets(asUser(ctx, user)); err != nil {
		t.Fatal(err)
	}
	if list[0].LastMessageAuthorKind != AuthorUser {
		t.Fatalf("用户追问后最后作者应为 user，得到 %q", list[0].LastMessageAuthorKind)
	}
}

func TestUserReplyStates(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx := asUser(ctx, user)
	actx := e.asAdmin(ctx, admin)

	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetStatus(actx, StatusInput{TicketID: tk.ID, Status: StatusResolved}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.UserReply(uctx, tk.ID, "用户追问一下", nil, nil); err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.MyTicket(uctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != StatusOpen || d.ResolvedAt != nil {
		t.Fatalf("已解决的单用户追问后重开成未解决且 resolved_at 空: status=%s", d.Status)
	}

	// 用户自己关闭也是已解决；之后再回复照样重开（不再有「已关闭不能回复」）
	if err := e.svc.UserClose(uctx, tk.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.UserReply(uctx, tk.ID, "关了又想问", nil, nil); err != nil {
		t.Fatalf("已解决的单用户回复应重开: %v", err)
	}
	var st string
	var reason *string
	if err := e.row(ctx, `SELECT status, closed_reason FROM tickets WHERE id = ?`, tk.ID).Scan(&st, &reason); err != nil {
		t.Fatal(err)
	}
	if st != StatusOpen || reason != nil {
		t.Fatalf("重开后应是未解决且关闭原因清空: %s %v", st, reason)
	}
	mustCode(t, e.svc.UserReply(uctx, tk.ID, "", nil, nil), errs.ValidationFailed)
}

func TestUserClose(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	uctx := asUser(ctx, user)
	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.UserClose(uctx, tk.ID, nil); err != nil {
		t.Fatal(err)
	}
	var reason string
	if err := e.row(ctx, `SELECT closed_reason FROM tickets WHERE id = ?`, tk.ID).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason != ClosedByUser {
		t.Fatal(reason)
	}
	var sys int
	if err := e.row(ctx, `SELECT count(*) FROM ticket_messages WHERE ticket_id = ? AND author_kind = 'system'`, tk.ID).Scan(&sys); err != nil {
		t.Fatal(err)
	}
	if sys < 1 {
		t.Fatal("应有系统消息")
	}
	mustCode(t, e.svc.UserClose(uctx, tk.ID, nil), errs.NotFound)
}

func TestWithdraw(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx := asUser(ctx, user)

	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	note := "撤回说明"
	if err := e.svc.Withdraw(uctx, tk.ID, note); err != nil {
		t.Fatal(err)
	}
	var reason string
	var closedNote *string
	if err := e.row(ctx, `SELECT closed_reason, closed_note FROM tickets WHERE id = ?`, tk.ID).Scan(&reason, &closedNote); err != nil {
		t.Fatal(err)
	}
	if reason != ClosedWithdrawn || closedNote == nil || *closedNote != note {
		t.Fatalf("withdraw 字段 reason=%s note=%v", reason, closedNote)
	}

	tk2, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("2")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AgentReply(e.asAdmin(ctx, admin), AgentReplyInput{TicketID: tk2.ID, Body: "公开了"}); err != nil {
		t.Fatal(err)
	}
	mustCode(t, e.svc.Withdraw(uctx, tk2.ID, ""), errs.Conflict)

	mustCode(t, e.svc.Withdraw(uctx, tk.ID, ""), errs.Conflict)

	tk3, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("3")})
	if err != nil {
		t.Fatal(err)
	}
	mustCode(t, e.svc.Withdraw(uctx, tk3.ID, strings.Repeat("x", 501)), errs.ValidationFailed)
}

func TestAuditOmitsTicketBody(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	uctx := asUser(ctx, user)
	secret := "秘密片段-" + randHex(8)
	body := createBody(secret)
	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.UserReply(uctx, tk.ID, "回复也含"+secret, nil, nil); err != nil {
		t.Fatal(err)
	}

	var blob *string
	q := `SELECT string_agg(data::text, E'\n') FROM audit_events WHERE action IN ('ticket.create','ticket.reply') AND resource_id = ?`
	if err := e.row(ctx, q, tk.ID).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	if blob == nil || !strings.Contains(*blob, "ticket_no") {
		t.Fatal("应能读到建单与回复的审计")
	}
	if strings.Contains(*blob, secret) {
		t.Fatalf("审计 data 含正文片段: %s", *blob)
	}
}
