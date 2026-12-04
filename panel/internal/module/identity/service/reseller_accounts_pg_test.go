package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestResellerAccountNumber(t *testing.T) {
	cases := []struct {
		email string
		want  int
	}{
		{"shop-000001@example.test", 1},
		{"Shop-001234@Example.TEST", 1234},
		{"shop-1234567@example.test", 1234567},
		{"shop-12345@example.test", 0}, // 不足六位不是我们拼的
		{"shop-00000a@example.test", 0},
		{"shop-000000@example.test", 0},
		{"shop-000001@other.test", 0},
		{"shopx-000001@example.test", 0},
	}
	for _, c := range cases {
		if got := resellerAccountNumber(c.email, "shop", "example.test"); got != c.want {
			t.Errorf("%s: got %d want %d", c.email, got, c.want)
		}
	}
	if got := resellerAccountEmail("shop", "example.test", 7); got != "shop-000007@example.test" {
		t.Fatalf("拼邮箱: %s", got)
	}
}

func TestResellerAccountsNumberingAndReferral(t *testing.T) {
	e, ctx := newEnv(t)
	email := uniqEmail(t, "rs")
	reseller := e.mkUser(t, ctx, email, "Passw0rd!long")
	at := strings.LastIndexByte(email, '@')
	local, domain := email[:at], email[at+1:]
	// 编号 3 已被别人（手工）注册：从 4 往后接
	e.mkUser(t, ctx, resellerAccountEmail(local, domain, 3), "Passw0rd!long")

	prepared, err := e.svc.PrepareResellerAccounts(ctx, reseller.ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared) != 2 || prepared[0].Email != resellerAccountEmail(local, domain, 4) || prepared[1].Email != resellerAccountEmail(local, domain, 5) {
		t.Fatalf("编号: %+v", prepared)
	}
	for _, p := range prepared {
		if len(p.password) != resellerPasswordLen || p.password == p.Email {
			t.Fatalf("口令应是 %d 位随机串: %q", resellerPasswordLen, p.password)
		}
		if ok, _, err := verifyPHC(p.password, p.phc); err != nil || !ok {
			t.Fatalf("哈希应对得上随机口令: %v %v", ok, err)
		}
	}
	if prepared[0].password == prepared[1].password {
		t.Fatal("两个账号口令不该一样")
	}
	accounts, err := e.svc.InsertResellerAccounts(ctx, reseller.ID, prepared)
	if err != nil || len(accounts) != 2 {
		t.Fatalf("建号: %+v %v", accounts, err)
	}
	for _, a := range accounts {
		ref, ok, err := e.svc.repo.Referrer(ctx, a.ID)
		if err != nil || !ok || ref.ID != reseller.ID {
			t.Fatalf("邀请人应是分销商: %+v %v %v", ref, ok, err)
		}
		var status string
		if err := e.row(ctx, `SELECT status FROM users WHERE id = ?`, a.ID).Scan(&status); err != nil || status != "active" {
			t.Fatalf("应是正常账号: %q %v", status, err)
		}
	}
	// 再准备一次接着编号
	more, err := e.svc.PrepareResellerAccounts(ctx, reseller.ID, 1)
	if err != nil || more[0].Email != resellerAccountEmail(local, domain, 6) {
		t.Fatalf("接着编号: %+v %v", more, err)
	}
	// 同一批再写一次：邮箱已占用，整批回 ErrResellerAccountTaken
	if _, err := e.svc.InsertResellerAccounts(ctx, reseller.ID, prepared); !errors.Is(err, ErrResellerAccountTaken) {
		t.Fatalf("重复写应回占用，got %v", err)
	}
}

func TestResellerAccountPasswords(t *testing.T) {
	e, ctx := newEnv(t)
	reseller := e.mkUser(t, ctx, uniqEmail(t, "rs"), "Passw0rd!long")
	prepared, err := e.svc.PrepareResellerAccounts(ctx, reseller.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := e.svc.InsertResellerAccounts(ctx, reseller.ID, prepared)
	if err != nil {
		t.Fatal(err)
	}
	acc := accounts[0].ID
	info := func() ResellerAccountInfo {
		t.Helper()
		m, err := e.svc.ResellerAccountInfos(ctx, []uuid.UUID{acc})
		if err != nil {
			t.Fatal(err)
		}
		return m[acc]
	}
	if got := info(); got.Password != prepared[0].password || got.Status != StatusActive {
		t.Fatalf("分销商应能看到建号时的口令: %+v", got)
	}

	// 分销商自设口令：校验口令策略、换哈希、踢登录
	if _, err := e.svc.SetResellerAccountPassword(ctx, reseller.ID, acc, "short"); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("太短的口令应拒: %v", err)
	}
	calls := len(e.revoker.calls)
	pw, err := e.svc.SetResellerAccountPassword(ctx, reseller.ID, acc, "Shop-Custom-2026")
	if err != nil || pw != "Shop-Custom-2026" || info().Password != pw {
		t.Fatalf("自设口令: %q %v %+v", pw, err, info())
	}
	if len(e.revoker.calls) != calls+1 {
		t.Fatal("改口令应踢掉登录")
	}
	// 重新随机
	pw, err = e.svc.SetResellerAccountPassword(ctx, reseller.ID, acc, "")
	if err != nil || len(pw) != resellerPasswordLen || info().Password != pw {
		t.Fatalf("随机口令: %q %v", pw, err)
	}
	// 老规则（口令 = 邮箱）以外的口令不被 reset-passwords 碰
	if ok, err := e.svc.ResetDefaultResellerPassword(ctx, reseller.ID, acc); err != nil || ok {
		t.Fatalf("已存口令的不该再换: %v %v", ok, err)
	}

	// 客户自己改密（任何写 user_passwords 的路径）后分销商不再握有口令
	phc, err := hashPHC("Customer-Own-2026")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.repo.UpsertPassword(ctx, acc, phc); err != nil {
		t.Fatal(err)
	}
	if got := info(); got.Password != "" {
		t.Fatalf("客户改密后应显示已改密: %+v", got)
	}
	if ok, err := e.svc.ResetDefaultResellerPassword(ctx, reseller.ID, acc); err != nil || ok {
		t.Fatalf("客户改过的不该被换: %v %v", ok, err)
	}

	// 老账号：口令还是邮箱 → 换成随机
	old := e.mkUser(t, ctx, uniqEmail(t, "old"), "Passw0rd!long")
	oldPHC, err := hashPHC(old.Email)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.repo.UpsertPassword(ctx, old.ID, oldPHC); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.svc.ResetDefaultResellerPassword(ctx, reseller.ID, old.ID); err != nil || !ok {
		t.Fatalf("口令 = 邮箱的老账号应换: %v %v", ok, err)
	}
	m, err := e.svc.ResellerAccountInfos(ctx, []uuid.UUID{old.ID})
	if err != nil || len(m[old.ID].Password) != resellerPasswordLen {
		t.Fatalf("换完应存随机口令: %+v %v", m, err)
	}
}

// reset-passwords 读出旧口令、验过「口令 = 邮箱」之后，客户自己改了密：写入时必须复核到、不动客户的新口令（合入前审查致命 1）。
// 用真提交的事务排出确定的交错：另开一个事务锁住账号的用户行，让重置停在写入事务的 LockUser 上（此时它已读完旧口令、验完），
// 客户这时改密并提交（改密只锁口令行，不被挡），再放开用户行。
func TestResellerResetSkipsPasswordChangedAfterRead(t *testing.T) {
	e, _ := newEnv(t)
	ctx := context.Background() // 真提交：重置与改密各自的事务都要落库，交错才有意义
	reseller := e.mkUser(t, ctx, uniqEmail(t, "rs"), "Passw0rd!long")
	acc := e.mkUser(t, ctx, uniqEmail(t, "old"), "Passw0rd!long")
	oldPHC, err := hashPHC(acc.Email) // 12-04 之前的旧规则：口令 = 邮箱，分销中心没存口令
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.repo.UpsertPassword(ctx, acc.ID, oldPHC); err != nil {
		t.Fatal(err)
	}

	// 另开一个真事务锁住用户行（FOR UPDATE，挡住写入事务开头的 FOR NO KEY UPDATE），收到 release 才回滚放开
	holderPID, release, holderDone := make(chan int, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		holderDone <- e.svc.tx.Do(ctx, func(ctx context.Context) error {
			var pid int
			if err := e.row(ctx, `SELECT pg_backend_pid() FROM users WHERE id = ? FOR UPDATE`, acc.ID).Scan(&pid); err != nil {
				return err
			}
			holderPID <- pid
			<-release
			return errors.New("回滚，放开用户行")
		})
	}()
	var pid int
	select {
	case pid = <-holderPID:
	case err := <-holderDone:
		t.Fatalf("锁用户行: %v", err)
	}
	released := false
	unlock := func() {
		if !released {
			released = true
			close(release)
			if err := <-holderDone; err == nil {
				t.Error("锁用户行的事务应回滚")
			}
		}
	}
	defer unlock()

	type result struct {
		ok  bool
		err error
	}
	done := make(chan result, 1)
	go func() {
		ok, err := e.svc.ResetDefaultResellerPassword(ctx, reseller.ID, acc.ID)
		done <- result{ok, err}
	}()
	// 等重置排到用户行锁上（已读完旧口令、验过）
	deadline := time.Now().Add(20 * time.Second)
	for {
		var n int
		if err := e.row(ctx, `SELECT count(*) FROM pg_stat_activity WHERE ? = ANY(pg_blocking_pids(pid))`, pid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			break
		}
		select {
		case r := <-done:
			t.Fatalf("重置没停在用户行锁上就返回了：%v %v", r.ok, r.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("等不到重置排上用户行锁")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 客户这时自己改密（另一个 service 实例，免得与重置共用假的会话吊销器）
	customer := e.build()
	customer.UseSessionRevoker(&fakeRevoker{})
	customer.UseStaffGuard(e.staff)
	const newPassword = "Customer-New-2026"
	if err := customer.ChangePassword(asUser(ctx, acc.ID), acc.Email, newPassword); err != nil {
		t.Fatalf("客户改密: %v", err)
	}
	unlock()

	var r result
	select {
	case r = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("重置一直没返回")
	}
	if r.err != nil || r.ok {
		t.Fatalf("客户改过密之后不该再重置：reset=%v err=%v", r.ok, r.err)
	}
	c, ok, err := e.svc.repo.CredentialByID(ctx, acc.ID)
	if err != nil || !ok || c.PHC == nil {
		t.Fatalf("读口令: %v %v", ok, err)
	}
	if valid, _, err := verifyPHC(newPassword, *c.PHC); err != nil || !valid {
		t.Fatalf("客户的新口令应仍有效：valid=%v err=%v", valid, err)
	}
	encs, err := e.svc.repo.ResellerPasswords(ctx, []uuid.UUID{acc.ID})
	if err != nil || len(encs) != 0 {
		t.Fatalf("分销商不该拿到客户账号的口令：%d %v", len(encs), err)
	}
	if n := e.auditCount(ctx, ActionPasswordSetByReseller, acc.ID); n != 0 {
		t.Fatalf("不该记分销中心改口令的审计：%d", n)
	}
}
