package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func asProviderAdmin(ctx context.Context, admin uuid.UUID) context.Context {
	return authn.With(ctx, authn.Principal{UserID: admin, SessionID: "s-admin", Audience: authn.AudienceAdmin})
}

// 没收过款的渠道：预检说物理删除、引用全 0；真删后行没了。
func TestDeleteUnusedProviderPurgesPG(t *testing.T) {
	e, ctx := newEnv(t)
	actx := asProviderAdmin(ctx, e.mkUser(t, ctx))
	p := e.mkFakeProvider(t, ctx, "fake-del-unused")

	pre, err := e.svc.PreviewDeleteProvider(actx, p.Code)
	if err != nil {
		t.Fatal(err)
	}
	if pre != (ProviderDeletePreview{Mode: DeletePurge}) {
		t.Fatalf("预检 %+v，期望物理删除、引用全 0", pre)
	}
	mode, err := e.svc.DeleteProvider(actx, p.Code)
	if err != nil || mode != pre.Mode {
		t.Fatalf("删除 mode=%q err=%v，期望与预检一致 %q", mode, err, pre.Mode)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM payment_providers WHERE code = ?`, p.Code); n != 0 {
		t.Fatalf("物理删除后还剩 %d 行", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND data->>'code' = ? AND data->>'mode' = 'purge'`,
		ActionProviderDeleted, p.Code); n != 1 {
		t.Fatalf("审计 %d 条", n)
	}
	if _, err := e.svc.DeleteProvider(actx, p.Code); errs.As(err) == nil || errs.As(err).Code != errs.NotFound {
		t.Fatalf("再删 %v，期望 not_found", err)
	}
}

// 有在途支付的渠道：预检说软删、在途 1 笔；删后不收新单、从用户端方式与默认列表消失，
// 在途那笔的成功回调照常入账（不因删除丢钱），收款仍指向原渠道；不能再启停、编辑、删除。
func TestDeleteUsedProviderSoftDeletesPG(t *testing.T) {
	e, ctx := newEnv(t)
	admin := e.mkUser(t, ctx)
	actx := asProviderAdmin(ctx, admin)
	p := e.mkFakeProvider(t, ctx, "fake-del-used")
	user := e.mkUser(t, ctx)
	orderID, orderNo := e.mkOrder(t, ctx, user)
	intent := e.createIntent(t, ctx, p.Code, orderID, orderNo, user, "9.90")

	pre, err := e.svc.PreviewDeleteProvider(actx, p.Code)
	if err != nil {
		t.Fatal(err)
	}
	if pre.Mode != DeleteSoft || pre.Intents != 1 || pre.PendingIntents != 1 || pre.Payments != 0 || pre.Blocked {
		t.Fatalf("预检 %+v，期望软删、在途 1 笔", pre)
	}
	mode, err := e.svc.DeleteProvider(actx, p.Code)
	if err != nil || mode != pre.Mode {
		t.Fatalf("删除 mode=%q err=%v，期望与预检一致 %q", mode, err, pre.Mode)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM payment_providers WHERE code = ? AND enabled AND NOT accepting_new AND deleted_by = ?`, p.Code, admin); n != 1 {
		t.Fatal("软删后应仍启用、停收新单、记删除人")
	}

	// 在途那笔照常入账
	ack, err := e.svc.HandleWebhook(ctx, p.Code, fakeInbound("evt-del-1", "payment.succeeded", "pay-del-1", intent.OutTradeNo, 990))
	if err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("删除后的在途回调 err=%v ack=%d %s", err, ack.HTTPStatus, ack.Body)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM payments WHERE order_id = ? AND provider_id = ?`, orderID, p.ID); n != 1 {
		t.Fatalf("在途回调应入账 1 笔，得 %d", n)
	}

	// 不收新单、不在用户端方式里
	order2, no2 := e.mkOrder(t, ctx, user)
	if _, err := e.svc.CreateIntent(ctx, CreateIntentInput{OrderID: order2, OrderNo: no2, UserID: user, Amount: dec("9.90"),
		ProviderCode: p.Code, Title: "测试订单", ClientIP: "203.0.113.1"}); err == nil {
		t.Fatal("已删除的渠道还能发起新支付")
	}
	methods, err := e.svc.PaymentMethods(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range methods {
		if m.Provider == p.Code {
			t.Fatal("用户端付款方式里还有已删除的渠道")
		}
	}

	live, err := e.svc.ListProviders(actx)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range live {
		if v.Code == p.Code {
			t.Fatal("默认列表里还有已删除的渠道")
		}
	}
	gone, err := e.svc.DeletedProviders(actx)
	if err != nil || len(gone) != 1 || gone[0].Code != p.Code || gone[0].DisplayName != "Fake" {
		t.Fatalf("deleted 列表 %+v err=%v", gone, err)
	}
	if gone[0].DeletedAt == nil || gone[0].DeletedByEmail == nil {
		t.Fatalf("删除人与时间 %+v", gone[0])
	}

	if err := e.svc.ToggleProvider(actx, p.Code, true, true); !errors.Is(err, ErrProviderDeleted) {
		t.Fatalf("启用已删除的渠道 %v", err)
	}
	if _, err := e.svc.UpdateProvider(actx, p.Code, ProviderSettings{DisplayName: "x"}); !errors.Is(err, ErrProviderDeleted) {
		t.Fatalf("编辑已删除的渠道 %v", err)
	}
	if _, err := e.svc.DeleteProvider(actx, p.Code); !errors.Is(err, ErrProviderDeleted) {
		t.Fatalf("再删 %v", err)
	}
}

// 线下收款是内置渠道：预检回删不掉、原因与去处；真删回 409。
func TestDeleteOfflineProviderBlockedPG(t *testing.T) {
	e, ctx := newEnv(t)
	actx := asProviderAdmin(ctx, e.mkUser(t, ctx))
	pre, err := e.svc.PreviewDeleteProvider(actx, OfflineProviderCode)
	if err != nil {
		t.Fatal(err)
	}
	if !pre.Blocked || pre.Mode != "" || pre.Reason == "" || pre.Fix != FixProviderToggle {
		t.Fatalf("预检 %+v，期望删不掉并给原因与去处", pre)
	}
	if _, err := e.svc.DeleteProvider(actx, OfflineProviderCode); errs.As(err) == nil || errs.As(err).Code != errs.Conflict {
		t.Fatalf("删线下渠道 %v，期望 409", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM payment_providers WHERE code = ? AND deleted_at IS NULL`, OfflineProviderCode); n != 1 {
		t.Fatal("线下渠道被动了")
	}
}

// 删渠道的事务还没提交时来发起支付：等它提交，再按已删除（停收新单）拒绝，不在删掉的渠道上新开意图（PR #79 审查建议）。
// 没有这把锁时发起支付读到的是删除前的「收新单」，等外键检查放行后照样插进意图。
func TestBeginIntentWaitsForProviderDeletePG(t *testing.T) {
	e, ctx := newCommitEnv(t)
	user := e.mkUser(t, ctx)
	code := "fake-del-" + uuid.New().String()[:8]
	_ = e.mkFakeProvider(t, ctx, code)
	orderID, orderNo := e.mkOrder(t, ctx, user)

	locked, release, deleted := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		deleted <- e.txm.Do(ctx, func(ctx context.Context) error {
			if err := e.exec(ctx, `SELECT 1 FROM payment_providers WHERE code = ? FOR UPDATE`, code); err != nil {
				return err
			}
			if err := e.exec(ctx, `UPDATE payment_providers SET deleted_at = now(), accepting_new = false WHERE code = ?`, code); err != nil {
				return err
			}
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	begun := make(chan error, 1)
	go func() {
		begun <- e.txm.Do(ctx, func(ctx context.Context) error {
			_, err := e.svc.BeginIntent(ctx, e.intentInput(code, orderID, orderNo, user))
			return err
		})
	}()
	time.Sleep(300 * time.Millisecond)
	close(release)
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if err := <-begun; !errors.Is(err, ErrProviderPaused) {
		t.Fatalf("删除提交后发起支付应回停收新单，得 %v", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM payment_intents WHERE order_id = ?`, orderID); n != 0 {
		t.Fatalf("删掉的渠道上新开了 %d 条意图", n)
	}
}
