package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestAgentReplyPublic(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx := asUser(ctx, user)
	actx := e.asAdmin(ctx, admin)

	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "公开回复"}); err != nil {
		t.Fatal(err)
	}
	if len(e.notifier.notices) != 1 {
		t.Fatalf("应通知 1 次，得到 %d", len(e.notifier.notices))
	}
	n := e.notifier.notices[0]
	if n.UserID != user || n.TicketID != tk.ID {
		t.Fatal("通知主体不对")
	}
	var msgID uuid.UUID
	if err := e.row(ctx, `SELECT id FROM ticket_messages WHERE ticket_id = ? AND author_kind = 'agent' ORDER BY created_at DESC LIMIT 1`, tk.ID).Scan(&msgID); err != nil {
		t.Fatal(err)
	}
	if n.MessageID != msgID {
		t.Fatal("MessageID 应对上")
	}

	var status string
	var fr2 time.Time
	if err := e.row(ctx, `SELECT status, first_responded_at FROM tickets WHERE id = ?`, tk.ID).Scan(&status, &fr2); err != nil {
		t.Fatal(err)
	}
	if status != StatusOpen || fr2.IsZero() {
		t.Fatal("公开回复后仍是未解决且 first_responded_at 有值")
	}

	before := fr2
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "第二条公开"}); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT first_responded_at FROM tickets WHERE id = ?`, tk.ID).Scan(&fr2); err != nil {
		t.Fatal(err)
	}
	if !fr2.Equal(before) {
		t.Fatal("第二次公开回复不应改 first_responded_at")
	}
	if len(e.notifier.notices) != 2 {
		t.Fatal("第二条公开也应通知")
	}
}

func TestAgentReplyNotifierError(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	tk, err := e.svc.Create(asUser(ctx, user), CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	errDown := errors.New("notify down")
	e.notifier.err = errDown
	err = e.svc.AgentReply(e.asAdmin(ctx, admin), AgentReplyInput{TicketID: tk.ID, Body: "公开"})
	if !errors.Is(err, errDown) {
		t.Fatalf("应返回 notifier 错误，得到 %v", err)
	}
}

func TestSetStatus(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	actx := e.asAdmin(ctx, admin)
	tk, err := e.svc.Create(asUser(ctx, user), CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}

	mustCode(t, e.svc.SetStatus(actx, StatusInput{TicketID: tk.ID, Status: "pending_user"}), errs.ValidationFailed)
	mustCode(t, e.svc.SetStatus(actx, StatusInput{TicketID: tk.ID, Status: "closed"}), errs.ValidationFailed)

	if err := e.svc.SetStatus(actx, StatusInput{TicketID: tk.ID, Status: StatusResolved}); err != nil {
		t.Fatal(err)
	}
	var reason string
	if err := e.row(ctx, `SELECT closed_reason FROM tickets WHERE id = ?`, tk.ID).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason != ClosedByAgent {
		t.Fatal(reason)
	}

	// 已解决再标未解决：已解决相关列全部清空
	if err := e.svc.SetStatus(actx, StatusInput{TicketID: tk.ID, Status: StatusOpen}); err != nil {
		t.Fatal(err)
	}
	var resolvedAt, closedAt *time.Time
	var reopenReason *string
	if err := e.row(ctx, `SELECT resolved_at, closed_at, closed_reason FROM tickets WHERE id = ?`, tk.ID).Scan(&resolvedAt, &closedAt, &reopenReason); err != nil {
		t.Fatal(err)
	}
	if resolvedAt != nil || closedAt != nil || reopenReason != nil {
		t.Fatal("重新打开应清已解决相关列")
	}

	tk2, err := e.svc.Create(asUser(ctx, user), CreateInput{Category: "other", Body: createBody("2")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetStatus(actx, StatusInput{TicketID: tk2.ID, Status: StatusActionEscalate}); err != nil {
		t.Fatal(err)
	}
	var pri, st2 string
	var esc *time.Time
	if err := e.row(ctx, `SELECT priority, status, escalated_at FROM tickets WHERE id = ?`, tk2.ID).Scan(&pri, &st2, &esc); err != nil {
		t.Fatal(err)
	}
	if pri != PriorityHigh || st2 != StatusOpen || esc == nil {
		t.Fatalf("升级是动作：priority=%s status=%s escalated_at=%v", pri, st2, esc)
	}

	mustCode(t, e.svc.SetStatus(actx, StatusInput{TicketID: tk2.ID, Status: StatusResolved, Reason: strings.Repeat("r", 501)}), errs.ValidationFailed)

	var sysCnt int
	if err := e.row(ctx, `SELECT count(*) FROM ticket_messages WHERE ticket_id = ? AND author_kind = 'system'`, tk.ID).Scan(&sysCnt); err != nil {
		t.Fatal(err)
	}
	if sysCnt < 2 {
		t.Fatalf("每次改状态应有系统消息，得到 %d", sysCnt)
	}
}

func TestEscalateOverdue(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx := asUser(ctx, user)
	t1, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("a")})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("b")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE tickets SET sla_first_response_due = now() - interval '1 hour', sla_resolution_due = now() + interval '1 hour' WHERE id = ?`, t1.ID); err != nil {
		t.Fatal(err)
	}

	n, err := e.svc.EscalateOverdueScheduled(ctx)
	if err != nil || n != 1 {
		t.Fatalf("首轮应升级 1 张，得到 n=%d err=%v", n, err)
	}
	var st string
	var escAt *time.Time
	if err := e.row(ctx, `SELECT status, escalated_at FROM tickets WHERE id = ?`, t1.ID).Scan(&st, &escAt); err != nil {
		t.Fatal(err)
	}
	if st != StatusOpen || escAt == nil {
		t.Fatalf("超时升级只记升级时间、状态仍是未解决：status=%s escalated_at=%v", st, escAt)
	}
	var sys int
	if err := e.row(ctx, `SELECT count(*) FROM ticket_messages WHERE ticket_id = ? AND body LIKE '%SLA%'`, t1.ID).Scan(&sys); err != nil {
		t.Fatal(err)
	}
	if sys < 1 {
		t.Fatal("应有 SLA 系统消息")
	}

	if _, err := e.svc.EscalateOverdue(uctx, nil); err == nil {
		t.Fatal("用户端会话不应能手动触发升级")
	}
	n, err = e.svc.EscalateOverdue(e.asAdmin(ctx, admin), func(int) (idemsvc.Response, error) { return idemsvc.Response{}, nil })
	if err != nil || n != 0 {
		t.Fatalf("第二轮应 0，得到 n=%d err=%v", n, err)
	}

	// 升级过、仍没公开回复：不会被再次自动升级
	n, err = e.svc.EscalateOverdueScheduled(ctx)
	if err != nil || n != 0 {
		t.Fatalf("升级过的单不应再次自动升级，n=%d err=%v", n, err)
	}

	if err := e.exec(ctx, `UPDATE tickets SET sla_first_response_due = now() - interval '2 hour' WHERE id = ?`, t2.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AgentReply(e.asAdmin(ctx, admin), AgentReplyInput{TicketID: t2.ID, Body: "已回复"}); err != nil {
		t.Fatal(err)
	}
	n, err = e.svc.EscalateOverdueScheduled(ctx)
	if err != nil || n != 0 {
		t.Fatalf("已公开回复的过期单不应升级，n=%d err=%v", n, err)
	}
}

func TestQueueFiltersAndShape(t *testing.T) {
	e, ctx := newEnv(t)
	plan := "专业版"
	user := e.mkUser(t, ctx, nil)
	e.plans.plans[user] = plan
	admin := e.mkAdmin(t, ctx, nil)
	uctx := asUser(ctx, user)
	actx := e.asAdmin(ctx, admin)

	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("queue")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.UserReply(uctx, tk.ID, "用户再说话", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetStatus(actx, StatusInput{TicketID: tk.ID, Status: StatusActionEscalate}); err != nil {
		t.Fatal(err)
	}

	tk2, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("plain")})
	if err != nil {
		t.Fatal(err)
	}

	rows, total, err := e.svc.Queue(actx, QueueFilter{Statuses: []string{StatusOpen}, Limit: 50})
	if err != nil || total < 2 {
		t.Fatalf("队列 total=%d err=%v", total, err)
	}
	if rows[0].ID != tk.ID || rows[0].Status != StatusOpen || rows[0].EscalatedAt == nil {
		t.Fatal("升级的应排最前")
	}
	if rows[0].UserEmail == "" || rows[0].UserActivePlan == nil || *rows[0].UserActivePlan != plan {
		t.Fatal("UserEmail / UserActivePlan")
	}
	// 最后一条是改状态的系统消息，但未读只看人发的消息（用户 2026-10-14 定）：取到的是用户追问
	if rows[0].LastMessageAuthorKind != AuthorUser {
		t.Fatalf("最后非系统消息应为用户，得到 %q", rows[0].LastMessageAuthorKind)
	}
	// 用户首帖、用户追问、改状态系统消息
	if rows[0].MessageCount != 3 {
		t.Fatalf("MessageCount 应含系统消息，得到 %d", rows[0].MessageCount)
	}

	frag := strings.Split(e.users.contacts[user].Email, "@")[0]
	rows, _, err = e.svc.Queue(actx, QueueFilter{Query: frag, Limit: 50})
	if err != nil || len(rows) == 0 {
		t.Fatalf("按邮箱搜: %v len=%d", err, len(rows))
	}
	rows, _, err = e.svc.Queue(actx, QueueFilter{Query: tk.TicketNo[2:6], Limit: 50})
	if err != nil || len(rows) == 0 {
		t.Fatalf("按工单号搜: %v", err)
	}

	if err := e.exec(ctx, `UPDATE tickets SET sla_first_response_due = now() - interval '1 hour' WHERE id = ?`, tk2.ID); err != nil {
		t.Fatal(err)
	}
	rows, _, err = e.svc.Queue(actx, QueueFilter{OnlyBreached: true, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.ID == tk2.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("OnlyBreached 应包含过期未响应工单")
	}
}

// 后台队列：recent 排序按最后一条消息时间倒序；搜索含正文、不挑状态，撤回的正文搜不到
func TestQueueRecentAndBodySearch(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx, actx := asUser(ctx, user), e.asAdmin(ctx, admin)

	a, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("a")})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("b")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: a.ID, Body: "斑马关键词示例"}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: b.ID, Body: "长颈鹿关键词九九"}); err != nil {
		t.Fatal(err)
	}
	// 消息表只追加，事务内临时绕过守卫改时间（只给测试库用）；事务内 now() 恒等于事务开始时间，所以时间显式写死
	if err := e.exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE ticket_messages SET created_at = now() - interval '5 hours' WHERE ticket_id = ?`, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE ticket_messages SET created_at = now() - interval '9 hours' WHERE ticket_id = ? AND author_kind = 'user'`, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE ticket_messages SET created_at = now() - interval '1 hour' WHERE ticket_id = ? AND author_kind = 'agent'`, b.ID); err != nil {
		t.Fatal(err)
	}
	// 把 b 关掉：搜索与已解决排序都不能因为状态漏掉它
	if err := e.svc.SetStatus(actx, StatusInput{TicketID: b.ID, Status: StatusResolved}); err != nil {
		t.Fatal(err)
	}
	// 关单插的系统消息压到 2 小时前：b 最后一条仍是 1 小时前的客服回复，整体比 a 新。
	// 建单顺序 a 在前，缺省排序 a 也在前，所以只有 recent 才能把 b 排到前面
	if err := e.exec(ctx, `UPDATE ticket_messages SET created_at = now() - interval '2 hours' WHERE ticket_id = ? AND author_kind = 'system'`, b.ID); err != nil {
		t.Fatal(err)
	}

	pos := func(rows []Ticket, id uuid.UUID) int {
		for i, r := range rows {
			if r.ID == id {
				return i
			}
		}
		return -1
	}
	rows, _, err := e.svc.Queue(actx, QueueFilter{Recent: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if pa, pb := pos(rows, a.ID), pos(rows, b.ID); pa < 0 || pb < 0 || pb > pa {
		t.Fatalf("recent 应按最后消息时间倒序（b 在 a 前）：a=%d b=%d", pa, pb)
	}

	rows, _, err = e.svc.Queue(actx, QueueFilter{Query: "长颈鹿关键词", Recent: true, Limit: 100})
	if err != nil || pos(rows, b.ID) < 0 || pos(rows, a.ID) >= 0 {
		t.Fatalf("正文搜索应命中已关闭的 b、不命中 a：err=%v len=%d", err, len(rows))
	}

	// 撤回后的正文搜不到
	d, err := e.svc.AdminTicket(actx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	var msgID uuid.UUID
	for _, m := range d.Messages {
		if m.AuthorKind == AuthorAgent {
			msgID = m.ID
		}
	}
	if err := e.svc.WithdrawMessage(actx, MessageWithdrawInput{TicketID: b.ID, MessageID: msgID, Version: 1}); err != nil {
		t.Fatal(err)
	}
	rows, _, err = e.svc.Queue(actx, QueueFilter{Query: "长颈鹿关键词", Recent: true, Limit: 100})
	if err != nil || pos(rows, b.ID) >= 0 {
		t.Fatalf("撤回后的正文不应被搜到：err=%v", err)
	}
}

func TestAdminTicketAuthorName(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	an := "管理员显示名"
	admin := e.mkAdmin(t, ctx, &an)
	actx := e.asAdmin(ctx, admin)
	tk, err := e.svc.Create(asUser(ctx, user), CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "回复"}); err != nil {
		t.Fatal(err)
	}
	d, err := e.svc.AdminTicket(actx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, m := range d.Messages {
		if m.AuthorKind == AuthorAgent {
			seen = true
			if m.AuthorName == nil || *m.AuthorName != an {
				t.Fatalf("客服 AuthorName 应为 %q", an)
			}
		}
	}
	if !seen {
		t.Fatal("后台应见客服回复")
	}
	_, err = e.svc.AdminTicket(actx, uuid.New())
	mustCode(t, err, errs.NotFound)
}

// 后台详情带提单 IP：从审计 ticket.create 的封存来源解出；没接 SourceIPs 或没有审计时为空串
func TestAdminTicketCreatedIP(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	actx := e.asAdmin(ctx, admin)
	tk, err := e.svc.Create(asUser(ctx, user), CreateInput{Category: "other", Body: createBody("ip")})
	if err != nil {
		t.Fatal(err)
	}

	d, err := e.svc.AdminTicket(actx, tk.ID)
	if err != nil || d.CreatedIP != "" {
		t.Fatalf("没接来源 IP 读取时应为空串：ip=%q err=%v", d.CreatedIP, err)
	}

	e.svc.UseSourceIPs(e.audit)
	d, err = e.svc.AdminTicket(actx, tk.ID)
	if err != nil || d.CreatedIP != "203.0.113.50" {
		t.Fatalf("应显示提单时的来源 IP：ip=%q err=%v", d.CreatedIP, err)
	}

	// 回复不改提单 IP；没有 ticket.create 审计的单（别的对象 id）为空串
	ip, err := e.audit.ResourceSourceIP(actx, ActionCreate, ResourceTicket, uuid.New())
	if err != nil || ip != "" {
		t.Fatalf("没有审计应回空串：ip=%q err=%v", ip, err)
	}
}

// 「待处理」= 未解决且最后一条公开消息不是客服发的；系统消息不改变它
func TestQueueAwaitingAgent(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx, actx := asUser(ctx, user), e.asAdmin(ctx, admin)
	mk := func(tag string) Ticket {
		tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody(tag)})
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	fresh := mk("fresh")      // 只有用户的话：待处理
	replied := mk("replied")  // 客服已回复：不待处理
	followed := mk("follow")  // 客服回复后用户又说：待处理
	resolved := mk("resolve") // 已解决：不待处理

	reply := func(id uuid.UUID) {
		if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: id, Body: "回复内容"}); err != nil {
			t.Fatal(err)
		}
	}
	reply(replied.ID)
	reply(followed.ID)
	if err := e.svc.UserReply(uctx, followed.ID, "我又补充一下", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetStatus(actx, StatusInput{TicketID: resolved.ID, Status: StatusResolved}); err != nil {
		t.Fatal(err)
	}

	rows, _, err := e.svc.Queue(actx, QueueFilter{Statuses: []string{StatusOpen}, AwaitingAgent: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]bool{}
	for _, r := range rows {
		got[r.ID] = true
	}
	for id, want := range map[uuid.UUID]bool{fresh.ID: true, replied.ID: false, followed.ID: true, resolved.ID: false} {
		if got[id] != want {
			t.Fatalf("工单 %s 待处理应为 %v，得到 %v", id, want, got[id])
		}
	}
}

func TestMacros(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.mkAdmin(t, ctx, nil)
	actx := e.asAdmin(ctx, admin)

	id, err := e.svc.SaveMacro(actx, nil, MacroInput{Title: "问候", Body: "您好"})
	if err != nil {
		t.Fatal(err)
	}
	macros, err := e.svc.ListMacros(actx)
	if err != nil || len(macros) != 1 || macros[0].Title != "问候" {
		t.Fatalf("列表: %v %+v", err, macros)
	}
	_, err = e.svc.SaveMacro(actx, &id, MacroInput{Title: "新标题", Body: "新正文"})
	if err != nil {
		t.Fatal(err)
	}
	macros, _ = e.svc.ListMacros(actx)
	if macros[0].Title != "新标题" {
		t.Fatal("覆盖后标题应变")
	}
	bad := uuid.New()
	_, err = e.svc.SaveMacro(actx, &bad, MacroInput{Title: "x", Body: "y"})
	mustCode(t, err, errs.NotFound)
	mustCode(t, e.svc.DeleteMacro(actx, bad), errs.NotFound)
	_, err = e.svc.SaveMacro(actx, nil, MacroInput{Title: strings.Repeat("标", 21), Body: "正文"})
	mustCode(t, err, errs.ValidationFailed)
	if err := e.svc.DeleteMacro(actx, id); err != nil {
		t.Fatal(err)
	}
	macros, _ = e.svc.ListMacros(actx)
	if len(macros) != 0 {
		t.Fatal("删除后列表应空")
	}
}

func TestCustomerForbiddenOnAdminAPI(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	_, _, err := e.svc.Queue(asUser(ctx, user), QueueFilter{})
	mustCode(t, err, errs.Forbidden)
}

func TestTicketLabels(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	tk, err := e.svc.Create(asUser(ctx, user), CreateInput{Category: "other", Body: createBody("")})
	if err != nil {
		t.Fatal(err)
	}
	labels, err := e.svc.TicketLabels(ctx, []uuid.UUID{tk.ID})
	if err != nil || labels[tk.ID] != tk.TicketNo {
		t.Fatalf("TicketLabels: %v %v", err, labels)
	}
}
