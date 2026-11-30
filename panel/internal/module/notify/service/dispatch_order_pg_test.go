package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/notify/model"
)

// deadlineStore 记下 MarkSent 收到的 ctx 期限，其余原样转给真 repo。
type deadlineStore struct {
	store
	markSentDeadline time.Time
}

func (s *deadlineStore) MarkSent(ctx context.Context, id uuid.UUID) (bool, error) {
	s.markSentDeadline, _ = ctx.Deadline()
	return s.store.MarkSent(ctx, id)
}

// 回写期限从发完那一刻起算：慢 SMTP 发完后，MarkSent 仍有完整的 dispatchWriteTimeout。
// 11-10 线上的写法在发送前就起算，发送一慢标记就超时，租约到期后整封重发。
func TestDispatchWriteBackDeadlineStartsAfterSend(t *testing.T) {
	e := newPG(t)
	ds := &deadlineStore{store: e.repo}
	svc, err := newService(ds, e.svc.tx, e.keys, e.st, e.audit, e.queue, e.sender)
	if err != nil {
		t.Fatal(err)
	}
	e.send(t, TemplateEmailVerify)
	e.sender.delay = 400 * time.Millisecond
	if n, err := svc.Dispatch(e.ctx); err != nil || n != 1 {
		t.Fatalf("dispatch %d %v", n, err)
	}
	if ds.markSentDeadline.IsZero() {
		t.Fatal("MarkSent 没被调用或 ctx 没有期限")
	}
	left := ds.markSentDeadline.Sub(e.sender.lastEnd)
	if left < dispatchWriteTimeout-100*time.Millisecond {
		t.Fatalf("发完后回写只剩 %v，应接近 %v", left, dispatchWriteTimeout)
	}
	if rows := e.rows(t); len(rows) != 1 || rows[0].Status != model.StatusSent {
		t.Fatalf("rows %+v", rows)
	}
}

// 群发排在后面：先排进来的几封群发不挡验证码，事务类先认领、服务类其次、群发最后。
func TestClaimDeliveriesTiers(t *testing.T) {
	e := newPG(t)
	for range 3 {
		if err := e.svc.SendToAddress(e.ctx, TemplateBroadcast, "user@example.com",
			map[string]string{"subject": "活动", "body": "正文"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	e.send(t, TemplateEmailVerify)

	first, last := claimTiers(ChannelEmail)
	got, err := e.repo.ClaimDeliveries(e.ctx, ChannelEmail, 1, time.Minute, first, last)
	if err != nil || len(got) != 1 || got[0].TemplateCode != TemplateEmailVerify {
		t.Fatalf("应先认领验证码：%+v %v", got, err)
	}
	rest, err := e.repo.ClaimDeliveries(e.ctx, ChannelEmail, 10, time.Minute, first, last)
	if err != nil || len(rest) != 3 {
		t.Fatalf("rest %d %v", len(rest), err)
	}
	for _, d := range rest {
		if d.TemplateCode != TemplateBroadcast {
			t.Fatalf("rest %+v", d)
		}
	}
}

func TestClaimTiersByCategory(t *testing.T) {
	first, last := claimTiers(ChannelEmail)
	for _, code := range []string{TemplateEmailVerify, TemplatePasswordReset, TemplateLoginLink} {
		if !slices.Contains(first, code) {
			t.Fatalf("%s 应在第一档：%v", code, first)
		}
	}
	if !slices.Equal(last, []string{TemplateBroadcast}) {
		t.Fatalf("最后一档只有群发：%v", last)
	}
	for _, code := range []string{TemplateSubscriptionExpiring, TemplateQuotaWarning} {
		if slices.Contains(first, code) || slices.Contains(last, code) {
			t.Fatalf("%s 应在中间一档", code)
		}
	}
}

func TestHasSendBudget(t *testing.T) {
	if !hasSendBudget(context.Background()) {
		t.Fatal("没有期限时应可发")
	}
	near, cancel := context.WithTimeout(context.Background(), dispatchSendReserve-time.Second)
	defer cancel()
	if hasSendBudget(near) {
		t.Fatal("离期限不足 dispatchSendReserve 时不应再发")
	}
	far, cancel2 := context.WithTimeout(context.Background(), dispatchSendReserve+time.Minute)
	defer cancel2()
	if !hasSendBudget(far) {
		t.Fatal("时间够时应可发")
	}
	done, cancel3 := context.WithCancel(context.Background())
	cancel3()
	if hasSendBudget(done) {
		t.Fatal("已取消时不应再发")
	}
}

// 任务期限快到时一封都不开始发，行留在队列里（租约到期再认领），不会发到一半被掐断。
func TestDispatchStopsNearDeadline(t *testing.T) {
	e := newPG(t)
	e.send(t, TemplateEmailVerify)
	ctx, cancel := context.WithTimeout(e.ctx, dispatchSendReserve-time.Second)
	defer cancel()
	if n, err := e.svc.Dispatch(ctx); err != nil || n != 0 {
		t.Fatalf("dispatch %d %v", n, err)
	}
	if len(e.sender.sent) != 0 {
		t.Fatal("不应开始发送")
	}
	if rows := e.rows(t); len(rows) != 1 || rows[0].Status != model.StatusQueued {
		t.Fatalf("rows %+v", rows)
	}
}
