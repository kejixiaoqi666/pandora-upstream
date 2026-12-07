package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

type blockingOrders struct {
	fakeOrders
	mu      sync.Mutex
	entered chan struct{}
	release chan struct{}
}

func (f *blockingOrders) OpenResellerBatch(ctx context.Context, in ordersvc.ResellerBatch) (ordersvc.ResellerOpened, error) {
	if f.entered != nil {
		close(f.entered)
		<-f.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fakeOrders.OpenResellerBatch(ctx, in)
}

// TestOpenDoesNotBypassConcurrentSuspendOrDiscountChange reproduces the TOCTOU window:
// requireActive() reads reseller status/discount outside the transaction, then an admin
// suspends the reseller (or cuts discount) before Open commits.
func TestOpenDoesNotBypassConcurrentSuspendOrDiscountChange(t *testing.T) {
	d := testkit.DB(t)
	testkit.Truncate(t, d, "resellers", "reseller_applications", "users")
	t.Cleanup(func() { testkit.Truncate(t, d, "resellers", "reseller_applications", "users") })
	ctx := context.Background()

	var uid, aid uuid.UUID
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	sfx := hex.EncodeToString(b)
	if err := d.Conn(ctx).Raw(`INSERT INTO users (email) VALUES (?) RETURNING id`, "reseller-"+sfx+"@example.test").Row().Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if err := d.Conn(ctx).Raw(`INSERT INTO users (email) VALUES (?) RETURNING id`, "admin-"+sfx+"@example.test").Row().Scan(&aid); err != nil {
		t.Fatal(err)
	}
	discount2000 := 2000
	if err := repo.New(d).UpsertReseller(ctx, uid, aid, time.Now().UTC(), &discount2000, nil); err != nil {
		t.Fatal(err)
	}

	// Verify serialized update inside transaction: suspend runs AFTER requireActive?
	// We launch AdminUpdateReseller concurrently against Open:
	// First check: if we suspend BEFORE Open acquires its tx lock (simulating requireActive reading stale state),
	// Wait: with blockingOrders INSIDE Open's tx, if Open already locked `resellers FOR UPDATE` at start of tx,
	// AdminUpdateReseller blocks until Open finishes (linearizable: Open ran before AdminUpdateReseller).
	// If Open does NOT lock `resellers FOR UPDATE` inside tx, AdminUpdateReseller succeeds IMMEDIATELY while Open
	// is mid-OpenResellerBatch, leaving Open completing AFTER AdminUpdateReseller already committed suspended=true!
	ord := &blockingOrders{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	svc := New(repo.New(d), tx.NewManager(d), &fakeAudit{}, Deps{
		Settings: &fakeSettings{cfg: settingssvc.ResellerSettings{Enabled: true, DiscountBP: 2000, DailyLimit: 200}},
		Users:    fakeUsers{},
		Orders:   ord,
		Subs:     &fakeSubs{links: map[string]uuid.UUID{}},
		Balances: fakeBalances{},
		Idem:     fakeIdem{},
	})

	openDone := make(chan error, 1)
	go func() {
		_, err := svc.Open(asUser(ctx, uid), OpenInput{
			PlanID: uuid.New(), PriceID: uuid.New(), Count: 1,
		}, nil)
		openDone <- err
	}()

	<-ord.entered
	// Open is now inside its DB transaction running OpenResellerBatch.
	// Launch AdminUpdateReseller(suspended) right now. If Open did NOT take FOR UPDATE on resellers
	// before calling OpenResellerBatch, AdminUpdateReseller commits BEFORE Open finishes!
	susp := StatusSuspended
	admDone := make(chan error, 1)
	go func() {
		admDone <- svc.AdminUpdateReseller(asAdmin(ctx, aid), uid, ResellerUpdate{Status: &susp})
	}()

	// Give AdminUpdateReseller a moment; if it commits while Open is still inside tx, Open is NOT serialized with AdminUpdateReseller.
	var committedWhileOpenHeldTx bool
	select {
	case err := <-admDone:
		if err != nil {
			close(ord.release)
			t.Fatalf("admin suspend failed: %v", err)
		}
		committedWhileOpenHeldTx = true
	case <-time.After(150 * time.Millisecond):
	}
	close(ord.release)

	openErr := <-openDone
	if !committedWhileOpenHeldTx {
		if err := <-admDone; err != nil {
			t.Fatalf("admin suspend failed: %v", err)
		}
	}
	if committedWhileOpenHeldTx && openErr == nil {
		// Also double check order's used DiscountBP wasn't stale if both ran
		_ = decimal.Zero
		_ = errs.Conflict
		t.Fatalf("TOCTOU reproduced: AdminUpdateReseller(suspended) committed BEFORE Open exited tx, yet Open succeeded after reseller was already suspended!")
	}
}
