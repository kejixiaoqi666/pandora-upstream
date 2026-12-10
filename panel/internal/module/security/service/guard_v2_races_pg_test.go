package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/google/uuid"

	auditrepo "github.com/aegispanel/aegis/internal/module/audit/repo"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// serve 与 worker 是两个进程、各一个 Service：worker 写完租约、正在下发 1 kbps 时 serve 关掉开关，
// serve 的立即恢复要等 worker 下发完再读租约，最终订阅回到原限速，不留永久 1 kbps。
func TestCoUseDisableDuringKickRestoresPG(t *testing.T) {
	d := testkit.DB(t)
	testkit.Truncate(t, d, "guard_co_use_disconnects")
	// 同包别的用例按全表计数断言租约，提交的租约行用完清掉
	t.Cleanup(func() { testkit.Truncate(t, d, "guard_co_use_disconnects") })
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x07}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	audit, err := auditsvc.New(auditrepo.New(d), keys)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	mkSvc := func() *Service {
		s := New(repo.New(d), audit, nil)
		s.UseTx(tx.NewManager(d))
		s.now = func() time.Time { return now }
		return s
	}
	worker, serve := mkSvc(), mkSvc()

	ctx := reqid.With(context.Background(), reqid.New())
	ctx = reqmeta.With(ctx, reqmeta.Meta{IP: "203.0.113.42", UserAgent: "guard-pg-test/1.0"})
	mkUser := func(prefix string) uuid.UUID {
		var raw string
		if err := d.Conn(ctx).Raw("INSERT INTO users (email) VALUES (?) RETURNING id::text", prefix+"-"+uuid.NewString()[:8]+"@example.test").Scan(&raw).Error; err != nil {
			t.Fatal(err)
		}
		return uuid.MustParse(raw)
	}
	admin := mkUser("couse-race-admin")
	ctx = authn.With(ctx, authn.Principal{UserID: admin, SessionID: "s-couse-race", Audience: authn.AudienceAdmin})
	u := mkUser("couse-race-user")

	subID := uuid.New()
	prev := 80000
	kickStarted, releaseKick := make(chan struct{}), make(chan struct{})
	ctrl := &fakeCoUseController{
		metas:  map[uuid.UUID]CoUseSubMeta{subID: {SubscriptionID: subID, UserID: u, DeviceLimit: 2, ThrottleOverride: &prev}},
		counts: []CoUseExitCount{{SubscriptionID: subID, CleanExits: 4}},
		onKick: func(uuid.UUID, int) {
			close(kickStarted)
			<-releaseKick
		},
	}
	worker.UseCoUseController(ctrl)
	serve.UseCoUseController(ctrl)

	st, err := serve.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st.CouseDisconnect = true
	st.CouseDisconnectMinutes = 5
	if _, err := serve.SaveSettings(ctx, st, "开启合用短时断连"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		st.CouseDisconnect = false
		_, _ = serve.SaveSettings(ctx, st, "测试收尾关闭")
	})
	if _, err := worker.EnforceCoUseDisconnects(ctx); err != nil {
		t.Fatal(err)
	}

	workerDone := make(chan error, 1)
	go func() {
		_, err := worker.EnforceCoUseDisconnects(ctx)
		workerDone <- err
	}()
	<-kickStarted // worker 已写租约，正卡在下发 1 kbps

	serveDone := make(chan error, 1)
	go func() {
		off := st
		off.CouseDisconnect = false
		_, err := serve.SaveSettings(ctx, off, "关闭合用短时断连")
		serveDone <- err
	}()
	time.Sleep(300 * time.Millisecond) // 让 serve 的恢复先跑到抢锁处
	close(releaseKick)
	if err := <-workerDone; err != nil {
		t.Fatal(err)
	}
	if err := <-serveDone; err != nil {
		t.Fatal(err)
	}

	ctrl.mu.Lock()
	got := ctrl.metas[subID].ThrottleOverride
	ctrl.mu.Unlock()
	if got == nil || *got != prev {
		t.Fatalf("关开关与下发并发后订阅应回到原限速 %d，得 %v", prev, got)
	}
	active, err := serve.repo.ActiveCoUseDisconnects(ctx)
	if err != nil || len(active) != 0 {
		t.Fatalf("租约应全部恢复：%+v err=%v", active, err)
	}
}
