package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/audit/repo"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/google/uuid"
)

// 注册记录：明文 IP 解得开、同 IP 注册数按整个保留期数（窗口外的也算）、只取窗口内、新的在前。
func TestRegistrationsPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	svc := mustService(t, repo.New(d))

	ipA, ipB := "198.51.100.71", "198.51.100.72"
	a1, a2, b1 := uuid.New(), uuid.New(), uuid.New()
	for _, r := range []struct {
		id uuid.UUID
		ip string
	}{{a1, ipA}, {a2, ipA}, {b1, ipB}} {
		if err := svc.Write(userCtx(ctx, r.id, r.ip), Event{Action: "user.registered"}); err != nil {
			t.Fatal(err)
		}
	}
	// 登录不是注册，不算
	if err := svc.Write(userCtx(ctx, uuid.New(), ipA), Event{Action: "user.login"}); err != nil {
		t.Fatal(err)
	}

	regs, err := svc.Registrations(ctx, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]Registration{}
	for _, r := range regs {
		got[r.UserID] = r
	}
	if got[a1].IP != ipA || got[a1].SameIP != 2 || got[a2].SameIP != 2 {
		t.Fatalf("ipA %+v %+v", got[a1], got[a2])
	}
	if got[b1].IP != ipB || got[b1].SameIP != 1 {
		t.Fatalf("ipB %+v", got[b1])
	}
	for i := 1; i < len(regs); i++ {
		if regs[i].At.After(regs[i-1].At) {
			t.Fatalf("不是新的在前: %v", regs)
		}
	}

	later, err := svc.Registrations(ctx, time.Now().Add(time.Hour))
	if err != nil || len(later) != 0 {
		t.Fatalf("窗口外 len=%d err=%v", len(later), err)
	}
}
