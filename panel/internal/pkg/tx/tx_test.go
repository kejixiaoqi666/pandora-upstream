package tx

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/db"
	"go.uber.org/zap"
)

func openTestDB(t *testing.T) *db.DB {
	url := os.Getenv("PANDORA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("未设置 PANDORA_TEST_DATABASE_URL")
	}
	d, err := db.Open(context.Background(), db.Options{
		URL:      url,
		MaxConns: 4,
		Logger:   zap.NewNop(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := d.Conn(context.Background()).Exec(`
		CREATE TABLE IF NOT EXISTS tx_test_items (
			id bigserial primary key,
			name text not null
		)`).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.Conn(context.Background()).Exec(`DROP TABLE IF EXISTS tx_test_items`).Error
	})
	return d
}

func countByName(ctx context.Context, d *db.DB, name string) int64 {
	var n int64
	_ = d.Conn(ctx).Raw(`SELECT COUNT(*) FROM tx_test_items WHERE name = ?`, name).Scan(&n)
	return n
}

func TestDoCommitAndRollback(t *testing.T) {
	d := openTestDB(t)
	m := NewManager(d)
	ctx := context.Background()

	nameOK := "tx_commit_ok"
	if err := m.Do(ctx, func(ctx context.Context) error {
		return d.Conn(ctx).Exec(`INSERT INTO tx_test_items (name) VALUES (?)`, nameOK).Error
	}); err != nil {
		t.Fatal(err)
	}
	if countByName(ctx, d, nameOK) != 1 {
		t.Fatal("提交后应能读到行")
	}

	nameFail := "tx_commit_fail"
	err := m.Do(ctx, func(ctx context.Context) error {
		if err := d.Conn(ctx).Exec(`INSERT INTO tx_test_items (name) VALUES (?)`, nameFail).Error; err != nil {
			return err
		}
		return errors.New("故意失败")
	})
	if err == nil {
		t.Fatal("期望 fn 错误")
	}
	if countByName(ctx, d, nameFail) != 0 {
		t.Fatal("回滚后不应读到行")
	}
}

func TestNestedDo(t *testing.T) {
	d := openTestDB(t)
	m := NewManager(d)
	ctx := context.Background()
	name := "tx_nested"

	err := m.Do(ctx, func(outer context.Context) error {
		if err := d.Conn(outer).Exec(`INSERT INTO tx_test_items (name) VALUES (?)`, name).Error; err != nil {
			return err
		}
		return m.Do(outer, func(inner context.Context) error {
			return errors.New("内层失败")
		})
	})
	if err == nil {
		t.Fatal("期望内层错误向外传播")
	}
	if countByName(ctx, d, name) != 0 {
		t.Fatal("嵌套内层失败应整体回滚")
	}

	if err := m.Do(ctx, func(outer context.Context) error {
		return m.Do(outer, func(inner context.Context) error {
			return d.Conn(inner).Exec(`INSERT INTO tx_test_items (name) VALUES (?)`, name+"_ok").Error
		})
	}); err != nil {
		t.Fatal(err)
	}
	if countByName(ctx, d, name+"_ok") != 1 {
		t.Fatal("嵌套成功应只在最外层提交")
	}
}

func TestAfterCommit(t *testing.T) {
	d := openTestDB(t)
	m := NewManager(d)
	ctx := context.Background()

	var runs atomic.Int32
	if err := m.Do(ctx, func(ctx context.Context) error {
		AfterCommit(ctx, "k1", func(context.Context) { runs.Add(1) })
		AfterCommit(ctx, "k1", func(context.Context) { runs.Add(1) })
		return d.Conn(ctx).Exec(`INSERT INTO tx_test_items (name) VALUES (?)`, "hook_ok").Error
	}); err != nil {
		t.Fatal(err)
	}
	if runs.Load() != 1 {
		t.Fatalf("同 key 提交后应只执行一次，得到 %d", runs.Load())
	}

	runs.Store(0)
	_ = m.Do(ctx, func(ctx context.Context) error {
		AfterCommit(ctx, "k2", func(context.Context) { runs.Add(1) })
		return errors.New("回滚")
	})
	if runs.Load() != 0 {
		t.Fatal("回滚时不应执行 AfterCommit")
	}

	runs.Store(0)
	AfterCommit(ctx, "no_tx", func(context.Context) { runs.Add(1) })
	if runs.Load() != 1 {
		t.Fatal("无事务时应立即执行 AfterCommit")
	}
}

func TestUncommittedInvisibleOutsideTx(t *testing.T) {
	d := openTestDB(t)
	m := NewManager(d)
	ctx := context.Background()
	name := "tx_isolation"

	err := m.Do(ctx, func(txCtx context.Context) error {
		if err := d.Conn(txCtx).Exec(`INSERT INTO tx_test_items (name) VALUES (?)`, name).Error; err != nil {
			return err
		}
		if countByName(context.Background(), d, name) != 0 {
			return errors.New("提交前不带事务的读取不应看到行")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if countByName(ctx, d, name) != 1 {
		t.Fatal("提交后应可见")
	}
}

// InTx 只认 Do 的回调：外面已有的事务（如 testkit.TxCtx）不算，Do 回调里（新开或加入）都算，Do 返回后又不算。
func TestInTxOnlyInsideDo(t *testing.T) {
	outer := db.WithTxState(context.Background(), db.NewTxState(nil))
	if InTx(outer) {
		t.Fatal("Do 之外不应算在事务里")
	}
	m := &Manager{}
	var inside bool
	if err := m.Do(outer, func(ctx context.Context) error {
		inside = InTx(ctx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !inside {
		t.Fatal("Do 回调里应算在事务里")
	}
	if InTx(outer) {
		t.Fatal("Do 返回后外层 ctx 不应带标记")
	}
}

// 新开事务的分支（生产里 order.Pay 走的就是这条）：回调里 InTx 为真且确实拿到了事务；提交后的钩子与 Do 返回后都不算在事务里。
func TestInTxNewTxBranch(t *testing.T) {
	d := openTestDB(t)
	m := NewManager(d)
	ctx := context.Background()
	var inside, hasTxState, hookInTx bool
	hookRan := false
	if err := m.Do(ctx, func(ctx context.Context) error {
		inside = InTx(ctx)
		hasTxState = db.InTx(ctx)
		AfterCommit(ctx, "", func(ctx context.Context) {
			hookRan = true
			hookInTx = InTx(ctx)
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !inside || !hasTxState {
		t.Fatalf("新开事务的回调里应算在事务里：InTx=%v 有事务=%v", inside, hasTxState)
	}
	if !hookRan {
		t.Fatal("提交后钩子应已执行")
	}
	if hookInTx {
		t.Fatal("提交后钩子拿到的 ctx 不应算在事务里")
	}
	if InTx(ctx) {
		t.Fatal("Do 返回后外层 ctx 不应带标记")
	}
}

// syncCommit 读当前会话（ctx 里有事务就是那个事务）的 synchronous_commit。
func syncCommit(t *testing.T, ctx context.Context, d *db.DB) string {
	t.Helper()
	var v string
	if err := d.Conn(ctx).Raw(`SELECT current_setting('synchronous_commit')`).Scan(&v).Error; err != nil {
		t.Fatal(err)
	}
	return v
}

// DoAsyncCommit 自己开的事务里是 off、提交照常；加入外层事务时不改设置（外层的钱照旧等落盘）；
// SET LOCAL 只管这一个事务，连接回池后下一个事务又是 on。
func TestDoAsyncCommit(t *testing.T) {
	d := openTestDB(t)
	m := NewManager(d)
	ctx := context.Background()

	var inside string
	if err := m.DoAsyncCommit(ctx, func(ctx context.Context) error {
		inside = syncCommit(t, ctx, d)
		return d.Conn(ctx).Exec(`INSERT INTO tx_test_items (name) VALUES (?)`, "async_ok").Error
	}); err != nil {
		t.Fatal(err)
	}
	if inside != "off" || countByName(ctx, d, "async_ok") != 1 {
		t.Fatalf("自己开的事务应是 off 且提交，得到 %q、%d 行", inside, countByName(ctx, d, "async_ok"))
	}

	// 外层显式设成 on：不依赖库的缺省（orb 的开发库整库 synchronous_commit=off）
	var joined string
	if err := m.Do(ctx, func(outer context.Context) error {
		if err := d.Conn(outer).Exec(`SET LOCAL synchronous_commit = on`).Error; err != nil {
			return err
		}
		if err := m.DoAsyncCommit(outer, func(inner context.Context) error {
			joined = syncCommit(t, inner, d)
			return nil
		}); err != nil {
			return err
		}
		if v := syncCommit(t, outer, d); v != "on" {
			t.Errorf("加入之后外层事务应仍是 on，得到 %q", v)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if joined != "on" {
		t.Fatalf("加入外层事务时不应改设置，得到 %q", joined)
	}

	// 只有一条连接、会话级先设成 on（不依赖库的缺省）：异步提交的事务（提交与回滚各一次）用完后，
	// 同一条连接上的普通事务必须读回 on，设置不能漏进连接池
	one, err := db.Open(ctx, db.Options{URL: os.Getenv("PANDORA_TEST_DATABASE_URL"), MaxConns: 1, Logger: zap.NewNop()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = one.Close() })
	if err := one.Conn(ctx).Exec(`SET synchronous_commit = on`).Error; err != nil {
		t.Fatal(err)
	}
	mOne := NewManager(one)
	for _, fail := range []bool{false, true} {
		_ = mOne.DoAsyncCommit(ctx, func(context.Context) error {
			if fail {
				return errors.New("故意失败")
			}
			return nil
		})
		if err := mOne.Do(ctx, func(ctx context.Context) error {
			if v := syncCommit(t, ctx, one); v != "on" {
				t.Errorf("异步事务（失败=%v）之后，同一连接上的普通事务应是 on，得到 %q", fail, v)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	if err := m.DoAsyncCommit(ctx, func(ctx context.Context) error {
		if err := d.Conn(ctx).Exec(`INSERT INTO tx_test_items (name) VALUES (?)`, "async_fail").Error; err != nil {
			return err
		}
		return errors.New("故意失败")
	}); err == nil || countByName(ctx, d, "async_fail") != 0 {
		t.Fatal("fn 出错应回滚")
	}
}
