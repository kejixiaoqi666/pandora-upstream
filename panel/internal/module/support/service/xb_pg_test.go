package service

import (
	"context"
	"errors"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// xb-tg：须等客服回复（#35）、自动关闭（#36）、管理员工单提醒端口（#20）。

// fakeRules 返回预设的工单规则。
type fakeRules struct {
	rules settingssvc.SupportRules
}

func (f *fakeRules) SupportRules(context.Context) (settingssvc.SupportRules, error) {
	return f.rules, nil
}

// fakeAdminNotifier 记下管理员工单提醒。
type fakeAdminNotifier struct {
	notices []AdminTicketNotice
	err     error
}

func (f *fakeAdminNotifier) TicketActivity(_ context.Context, n AdminTicketNotice) error {
	if f.err != nil {
		return f.err
	}
	f.notices = append(f.notices, n)
	return nil
}

func TestWaitForReply(t *testing.T) {
	e, ctx := newEnv(t)
	rules := &fakeRules{rules: settingssvc.SupportRules{WaitForReply: true}}
	e.svc.UseSettings(rules)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx := asUser(ctx, user)

	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("wait")})
	if err != nil {
		t.Fatal(err)
	}
	// 最后一条是用户自己的：不许再发，详情标记禁用
	err = e.svc.UserReply(uctx, tk.ID, "我再补充一句", nil, nil)
	mustCode(t, err, errs.Conflict)
	if ee := errs.As(err); ee == nil || ee.Message != ErrWaitForAgent.Message {
		t.Fatalf("应为 ErrWaitForAgent，得到 %v", err)
	}
	d, err := e.svc.MyTicket(uctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !d.ReplyBlocked {
		t.Fatal("最后一条是用户消息时 ReplyBlocked 应为 true")
	}

	actx := e.asAdmin(ctx, admin)
	// 客服公开回复后放行
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: tk.ID, Body: "客服公开回复"}); err != nil {
		t.Fatal(err)
	}
	d, err = e.svc.MyTicket(uctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.ReplyBlocked {
		t.Fatal("客服回复后 ReplyBlocked 应为 false")
	}
	if err := e.svc.UserReply(uctx, tk.ID, "收到，谢谢", nil, nil); err != nil {
		t.Fatal(err)
	}

	// 开关关着：连发不拦
	rules.rules.WaitForReply = false
	if err := e.svc.UserReply(uctx, tk.ID, "再补一句", nil, nil); err != nil {
		t.Fatal(err)
	}
	d, err = e.svc.MyTicket(uctx, tk.ID)
	if err != nil || d.ReplyBlocked {
		t.Fatalf("开关关着 ReplyBlocked 应为 false，err=%v", err)
	}
}

func TestAdminTicketNotifier(t *testing.T) {
	e, ctx := newEnv(t)
	n := &fakeAdminNotifier{}
	e.svc.UseAdminNotifier(n)
	user := e.mkUser(t, ctx, nil)
	uctx := asUser(ctx, user)

	tk, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: "提醒标题\n" + createBody("notice")})
	if err != nil {
		t.Fatal(err)
	}
	if len(n.notices) != 1 {
		t.Fatalf("建单应有一条提醒，得到 %d", len(n.notices))
	}
	got := n.notices[0]
	if got.Kind != AdminNoticeOpened || got.UserID != user || got.TicketID != tk.ID || got.TicketNo != tk.TicketNo ||
		got.Subject != "提醒标题" || got.MessageID.String() == "00000000-0000-0000-0000-000000000000" {
		t.Fatalf("建单提醒 %+v", got)
	}

	if err := e.svc.UserReply(uctx, tk.ID, "用户回复正文", nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(n.notices) != 2 || n.notices[1].Kind != AdminNoticeUserReplied || n.notices[1].Body != "用户回复正文" {
		t.Fatalf("回复提醒 %+v", n.notices)
	}
	if n.notices[1].MessageID == got.MessageID {
		t.Fatal("两条提醒的消息 id 应不同")
	}

	// 提醒写去重键或投递失败（notify 读上下文失败不算，只写「—」）：错误从建单事务里返回，生产上整笔回滚。
	// 本环境整个用例跑在一个外层事务里（testkit.TxCtx），内层返回错误不会回滚，所以这里只查错误传出来了。
	n.err = errors.New("notify down")
	if _, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("rollback")}); err == nil {
		t.Fatal("提醒失败时建单应返回错误")
	}
}

func TestAutoCloseScheduled(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx, nil)
	admin := e.mkAdmin(t, ctx, nil)
	uctx := asUser(ctx, user)
	actx := e.asAdmin(ctx, admin)

	old, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("old")})
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("fresh")})
	if err != nil {
		t.Fatal(err)
	}
	waiting, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("waiting")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: old.ID, Body: "请提供截图"}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.AgentReply(actx, AgentReplyInput{TicketID: fresh.ID, Body: "请提供截图"}); err != nil {
		t.Fatal(err)
	}
	// 已解决的旧单不该被动：老单 old/waiting 3 天没消息，resolvedOld 已经是已解决
	resolvedOld, err := e.svc.Create(uctx, CreateInput{Category: "other", Body: createBody("resolved")})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.SetStatus(actx, StatusInput{TicketID: resolvedOld.ID, Status: StatusResolved}); err != nil {
		t.Fatal(err)
	}
	// old 是客服回复后没动静，waiting 是用户在等客服；固定 3 天，两种都算：超过 3 天没动的未解决单一律自动解决
	if err := e.exec(ctx, `UPDATE tickets SET updated_at = now() - interval '73 hours' WHERE id IN (?, ?, ?)`, old.ID, waiting.ID, resolvedOld.ID); err != nil {
		t.Fatal(err)
	}
	// 只过了 71 小时的不动
	if err := e.exec(ctx, `UPDATE tickets SET updated_at = now() - interval '71 hours' WHERE id = ?`, fresh.ID); err != nil {
		t.Fatal(err)
	}

	// 定时任务的 ctx 没有请求来源（审计据此记 system）；环境的 ctx 带着测试用的请求 IP，这里清掉
	n, err := e.svc.AutoCloseScheduled(reqmeta.With(ctx, reqmeta.Meta{}))
	if err != nil {
		t.Fatal(err)
	}
	if n < 2 {
		t.Fatalf("应至少自动解决 2 张，得到 %d", n)
	}

	var status, reason string
	if err := e.row(ctx, `SELECT status, coalesce(closed_reason, '') FROM tickets WHERE id = ?`, old.ID).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != StatusResolved || reason != ClosedAuto {
		t.Fatalf("old 应已自动关闭，得到 %s/%s", status, reason)
	}
	if err := e.row(ctx, `SELECT status, coalesce(closed_reason, '') FROM tickets WHERE id = ?`, waiting.ID).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != StatusResolved || reason != ClosedAuto {
		t.Fatalf("等客服的单同样 3 天没消息就自动解决，得到 %s/%s", status, reason)
	}
	if err := e.row(ctx, `SELECT status, coalesce(closed_reason, '') FROM tickets WHERE id = ?`, resolvedOld.ID).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != StatusResolved || reason != ClosedByAgent {
		t.Fatalf("已解决的单不该被改原因，得到 %s/%s", status, reason)
	}
	if err := e.row(ctx, `SELECT status FROM tickets WHERE id = ?`, fresh.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != StatusOpen {
		t.Fatalf("71 小时的单不该被关，得到 %s", status)
	}

	var sysMsgs int
	if err := e.row(ctx, `SELECT count(*) FROM ticket_messages WHERE ticket_id = ? AND author_kind = 'system'`, old.ID).Scan(&sysMsgs); err != nil {
		t.Fatal(err)
	}
	if sysMsgs != 1 {
		t.Fatalf("应有 1 条系统消息，得到 %d", sysMsgs)
	}
	var actorKind string
	if err := e.row(ctx, `SELECT actor_kind FROM audit_events WHERE action = ? AND resource_id = ?`, ActionAutoClose, old.ID).Scan(&actorKind); err != nil {
		t.Fatal(err)
	}
	if actorKind != "system" {
		t.Fatalf("自动关闭审计应记 system，得到 %s", actorKind)
	}

	// 再跑一轮不重复关
	n, err = e.svc.AutoCloseScheduled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT count(*) FROM ticket_messages WHERE ticket_id = ? AND author_kind = 'system'`, old.ID).Scan(&sysMsgs); err != nil {
		t.Fatal(err)
	}
	if sysMsgs != 1 {
		t.Fatalf("重跑后系统消息仍应为 1 条，得到 %d（本轮关 %d 张）", sysMsgs, n)
	}
}
