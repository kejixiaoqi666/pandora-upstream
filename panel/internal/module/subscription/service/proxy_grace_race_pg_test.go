package service

// 按服务器换代理身份带宽限时，与它并发的「立即作废旧凭据」的路径不能漏掉还没提交的宽限行（外部 PR #225 审查的两处）。
// 两个用例都控制提交顺序：带宽限的换身份（T1）已写宽限行、没提交；另一个事务（T2）此时开始、卡在订阅行锁上；
// T1 提交后 T2 继续。T2 要看得到 T1 的宽限行，否则旧凭据在别的服务器上还能用到宽限期满，或者宽限行成了孤儿。

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// graceRace 开 T1：在另一个 goroutine 的事务里给 subID 做 24 小时宽限的换身份，写完停住；返回的 commit 放行并等它提交。
func graceRace(t *testing.T, e *env, m *tx.Manager, subID uuid.UUID) (commit func()) {
	t.Helper()
	written, release, done := make(chan error, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- m.Do(context.Background(), func(ctx context.Context) error {
			n, err := e.svc.RotateProxyUUIDs(ctx, []uuid.UUID{subID}, 24*time.Hour, nil)
			if err == nil && n != 1 {
				err = fmt.Errorf("换了 %d 份", n)
			}
			written <- err
			if err != nil {
				return err
			}
			<-release
			return nil
		})
	}()
	if err := <-written; err != nil {
		t.Fatalf("T1 换身份: %v", err)
	}
	return func() {
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("T1 提交: %v", err)
		}
	}
}

// 入内鬼组换掉账号全部订阅的节点身份时，并发的带宽限换身份刚提交的宽限也要一起结束。
func TestInsiderRotateEndsConcurrentGracePG(t *testing.T) {
	e := newEnv(t)
	d := testkit.DB(t)
	ctx := context.Background()
	plan, ver := newPlan(t, e, ctx)
	user := newUser(t, e, ctx)
	sub := provision(t, e, ctx, user, plan, ver, "")

	commit := graceRace(t, e, tx.NewManager(d), sub.ID)
	done := make(chan error, 1)
	go func() {
		done <- tx.NewManager(d).Do(ctx, func(ctx context.Context) error {
			_, err := e.svc.RotateNodeIdentities(ctx, user)
			return err
		})
	}()
	waitLockWait(t, e, ctx)
	commit()
	if err := <-done; err != nil {
		t.Fatalf("T2 入内鬼组换身份: %v", err)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscription_proxy_graces WHERE subscription_id = ? AND ended_at IS NULL`, sub.ID); n != 0 {
		t.Fatalf("入内鬼组后还有 %d 条没结束的宽限，旧凭据在别的服务器上还能连", n)
	}
	list, err := e.svc.ServingSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := servingByID(list)[sub.ID]; ok && s.Grace != nil {
		t.Fatalf("入内鬼组后名单还带旧凭据 %+v", s.Grace)
	}
}

// 彻底删除已注销用户时，并发的带宽限换身份刚提交的宽限行要一起删掉，不留指向已删订阅的旧凭据。
func TestPurgeUserRemovesConcurrentGracePG(t *testing.T) {
	e := newEnv(t)
	d := testkit.DB(t)
	ctx := context.Background()
	plan, ver := newPlan(t, e, ctx)
	user := newUser(t, e, ctx)
	sub := provision(t, e, ctx, user, plan, ver, "")
	e.exec(t, ctx, `UPDATE users SET status = 'deleted', deleted_at = now() WHERE id = ?`, user)

	commit := graceRace(t, e, tx.NewManager(d), sub.ID)
	done := make(chan error, 1)
	go func() { done <- d.Base().Exec(`SELECT purge_user_data(?)`, user).Error }()
	waitLockWait(t, e, ctx)
	commit()
	if err := <-done; err != nil {
		t.Fatalf("T2 彻底删除: %v", err)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscriptions WHERE id = ?`, sub.ID); n != 0 {
		t.Fatalf("订阅没删掉（%d）", n)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscription_proxy_graces WHERE subscription_id = ?`, sub.ID); n != 0 {
		t.Fatalf("彻底删除后还留着 %d 条宽限行（指向已删订阅，带旧凭据）", n)
	}
}
