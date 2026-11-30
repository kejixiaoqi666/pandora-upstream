package service

// PR #73 审查 S1：通过申请与手改专属折扣按「当时的统一折扣」校验，读统一折扣要在同一事务里锁住设置行。
// 后台正在把统一折扣调低（事务还没提交）时，校验要等它提交、按新值判；不加锁会按旧值放行，写进一个比新统一折扣更优惠的专属折扣。

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/google/uuid"

	auditrepo "github.com/aegispanel/aegis/internal/module/audit/repo"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	settingsrepo "github.com/aegispanel/aegis/internal/module/settings/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

func TestOwnDiscountWaitsForConcurrentUnifiedChange(t *testing.T) {
	d := testkit.DB(t)
	_, rdb := testkit.Redis(t)
	keys, err := crypto.NewKeys(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x05}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := crypto.NewSealer(bytes.Repeat([]byte{7}, 32), 1)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := auditsvc.New(auditrepo.New(d), keys)
	if err != nil {
		t.Fatal(err)
	}
	txm := tx.NewManager(d)
	settings := settingssvc.New(settingsrepo.New(d), txm, sealer, rdb, audit)
	svc := New(repo.New(d), txm, &fakeAudit{}, Deps{
		Settings: settings, Users: fakeUsers{}, Orders: &fakeOrders{}, Subs: &fakeSubs{links: map[string]uuid.UUID{}}, Balances: fakeBalances{}, Idem: fakeIdem{},
	})
	bg := context.Background()
	clean := func() {
		testkit.Truncate(t, d, "resellers", "reseller_applications")
		if err := d.Conn(bg).Exec(`DELETE FROM settings WHERE key LIKE 'reseller.%'`).Error; err != nil {
			t.Fatal(err)
		}
	}
	clean()
	t.Cleanup(clean)
	newUser := func() uuid.UUID {
		var id uuid.UUID
		if err := d.Conn(bg).Raw(`INSERT INTO users (email) VALUES (?) RETURNING id`, "rl-"+uuid.NewString()[:12]+"@example.test").Row().Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	admin := newUser()
	actx := asAdmin(bg, admin)
	setUnified := func(ctx context.Context, bp int) error {
		return settings.SetResellerSettings(ctx, settingssvc.ResellerSettings{Enabled: true, DiscountBP: bp, DailyLimit: 200})
	}
	// lowerWhile 在一个事务里把统一折扣从 2000 调到 1000，写完后拖 300ms 再提交；locked 关上时那几行已锁住、新值未提交
	lowerWhile := func() (locked, done chan struct{}) {
		locked, done = make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			if err := txm.Do(actx, func(ctx context.Context) error {
				if err := setUnified(ctx, 1000); err != nil {
					return err
				}
				close(locked)
				time.Sleep(300 * time.Millisecond)
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
		return locked, done
	}
	bp := func(v int) *int { return &v }

	// 后台手改：统一 2000 时设 1500 合法，但统一正被调到 1000，等它提交后按 1000 判，422
	if err := setUnified(actx, 2000); err != nil {
		t.Fatal(err)
	}
	user := newUser()
	app, err := svc.Apply(asUser(bg, user), ApplyInput{Contact: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Approve(actx, app.ID, ApproveInput{}); err != nil {
		t.Fatal(err)
	}
	locked, done := lowerWhile()
	<-locked
	if err := svc.AdminUpdateReseller(actx, user, ResellerUpdate{Discount: &DiscountUpdate{BP: bp(1500)}}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("统一折扣并发调到 1000，手改 1500 应等它提交后按 1000 判 422，got %v", err)
	}
	<-done

	// 通过申请同理
	if err := setUnified(actx, 2000); err != nil {
		t.Fatal(err)
	}
	other := newUser()
	app2, err := svc.Apply(asUser(bg, other), ApplyInput{Contact: "x"})
	if err != nil {
		t.Fatal(err)
	}
	locked, done = lowerWhile()
	<-locked
	if err := svc.Approve(actx, app2.ID, ApproveInput{DiscountBP: bp(1500)}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("统一折扣并发调到 1000，通过时带 1500 应 422，got %v", err)
	}
	<-done
	var n int64
	if err := d.Conn(bg).Raw(`SELECT count(*) FROM resellers WHERE discount_bp = 1500`).Row().Scan(&n); err != nil || n != 0 {
		t.Fatalf("不该写进比新统一折扣更优惠的专属折扣：%d 行，err %v", n, err)
	}
}
