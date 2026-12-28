package certs

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 下单期间被 Purge（节点被删）：下单结果丢弃，刚写进 store 的证书也删掉（doIssue 的 purged 分支）。
// Purge 卡在「核过 gen、写证书之前」这一刻做完：它清掉的目录已被重建，saveCert 照常写进去，
// 只有 purged 分支的 remove 能把它删掉。
func TestManagerPurgeBeforeSaveDropsCert(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, newFakeClock())
	purged := 0
	setIssueBeforeSaveHook(t, func() {
		purged++
		if err := m.Purge(); err != nil {
			t.Errorf("Purge: %v", err)
		}
	})

	m.Want(wantIDs("127.0.0.1"))
	m.step(context.Background())

	if purged != 1 {
		t.Fatalf("下单没走到写证书那一步：钩子调了 %d 次", purged)
	}
	assertPurgedState(t, m, dir, "127.0.0.1")
}

// 下单的各个阶段都有多个 goroutine 反复 Purge：只靠 -race 与不 panic 判有没有数据竞争，
// 结束后不留证书、不留条目、不挂账户。每一轮从不同阶段开始连续 Purge，直到这次 step 返回。
func TestManagerConcurrentPurgeDuringIssue(t *testing.T) {
	useIdentityJitter(t)
	rounds := []struct {
		name string
		arm  func(t *testing.T, ca *testCA, m *Manager, start func())
	}{
		{"注册账户期间", func(t *testing.T, ca *testCA, _ *Manager, start func()) {
			ca.mu.Lock()
			ca.onNewAccount = start
			ca.mu.Unlock()
		}},
		{"下单期间", func(t *testing.T, ca *testCA, _ *Manager, start func()) {
			ca.mu.Lock()
			ca.onNewOrder = start
			ca.mu.Unlock()
		}},
		{"写证书之前", func(t *testing.T, _ *testCA, _ *Manager, start func()) {
			setIssueBeforeSaveHook(t, start)
		}},
		// 写完证书紧接着取一次 now：从这里开始 Purge，写盘不受打扰，后面核对 gen、删证书与 Purge 并发。
		{"写完证书之后", func(t *testing.T, _ *testCA, m *Manager, start func()) {
			var armed atomic.Bool
			setIssueBeforeSaveHook(t, func() { armed.Store(true) })
			base := m.now
			m.now = func() time.Time {
				if armed.CompareAndSwap(true, false) {
					start()
				}
				return base()
			}
		}},
	}
	for _, r := range rounds {
		t.Run(r.name, func(t *testing.T) {
			ca := startTestCA(t, true, "")
			dir := t.TempDir()
			m := newTestManager(t, ca, dir, newFakeClock())
			h := &purgeHammer{m: m, stopCh: make(chan struct{}), first: make(chan struct{})}
			t.Cleanup(h.stop)
			r.arm(t, ca, m, func() { h.start(t, 4) })

			m.Want(wantIDs("127.0.0.1"))
			m.step(context.Background())
			h.stop()

			if !h.started {
				t.Fatal("这一轮没走到开始 Purge 的那一步")
			}
			assertPurgedState(t, m, dir, "127.0.0.1")
		})
	}
	// 账户已挂上（续期本该走 ensureIssuer 的快路径）时，Purge 与读 issuer 并发。step 选件之后才能起
	// Purge（先起的话条目被清空、step 无事可办），所以照 step 的样子锁内取条目与 gen、直接调 doIssue。
	// 等 Purge 删掉 account.json 再调：这时至少一次 Purge 已在锁内写过 issuer，而本 goroutine 与它之间
	// 没有同步（文件状态不算 happens-before），doIssue 若不加锁读 issuer，-race 一定报出来。用通道或
	// 原子量等反而会建立先后关系、把竞争藏起来；只起不等的话读发生在 Purge 之前，之后的写经 m.mu
	// 排在读之后，同样报不出。
	t.Run("账户已挂上时", func(t *testing.T) {
		ca := startTestCA(t, true, "")
		dir := t.TempDir()
		m := newTestManager(t, ca, dir, newFakeClock())
		m.Want(wantIDs("127.0.0.1"))
		m.step(context.Background())
		if _, ok := m.Certificate("127.0.0.1"); !ok {
			t.Fatal("先签的那张证书没签下来")
		}
		m.mu.Lock()
		e, st, gen, attached := m.entries["127.0.0.1"], m.store, m.gen, m.issuer != nil
		m.mu.Unlock()
		if !attached {
			t.Fatal("先签一张之后账户应已挂上")
		}
		h := &purgeHammer{m: m, stopCh: make(chan struct{}), first: make(chan struct{})}
		t.Cleanup(h.stop)
		h.launch(4)
		account := filepath.Join(dir, "account.json")
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Microsecond) {
			if _, err := os.Stat(account); os.IsNotExist(err) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("Purge 没在时限内删掉 account.json")
			}
		}
		m.doIssue(context.Background(), "127.0.0.1", e, st, gen)
		h.stop()
		assertPurgedState(t, m, dir, "127.0.0.1")
	})
}

// purgeHammer 起 n 个 goroutine 反复 Purge，直到 stop。start 等第一次 Purge 做完才返回，
// 保证调用方之后的代码一定撞上已经变过的 gen，其余 Purge 与它并发。
type purgeHammer struct {
	m        *Manager
	once     sync.Once
	started  bool
	stopCh   chan struct{}
	stopOnce sync.Once
	first    chan struct{}
	firstOne sync.Once
	wg       sync.WaitGroup
}

func (h *purgeHammer) start(t *testing.T, n int) {
	h.once.Do(func() {
		h.launch(n)
		select {
		case <-h.first:
		case <-time.After(10 * time.Second):
			t.Error("第一次 Purge 没在时限内做完")
		}
	})
}

// launch 只起 goroutine、不等第一次 Purge：调用方紧接着做的事与第一次 Purge 也并发。
func (h *purgeHammer) launch(n int) {
	h.started = true
	for range n {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			for {
				_ = h.m.Purge()
				h.firstOne.Do(func() { close(h.first) })
				select {
				case <-h.stopCh:
					return
				default:
				}
			}
		}()
	}
}

func (h *purgeHammer) stop() {
	h.stopOnce.Do(func() { close(h.stopCh) })
	h.wg.Wait()
}

func setIssueBeforeSaveHook(t *testing.T, fn func()) {
	t.Helper()
	issueBeforeSaveHook = fn
	t.Cleanup(func() { issueBeforeSaveHook = nil })
}

// assertPurgedState：Purge 之后不发证书、没有条目、不挂账户，盘上也没有这个标识符的证书目录。
func assertPurgedState(t *testing.T, m *Manager, dir, id string) {
	t.Helper()
	if _, ok := m.Certificate(id); ok {
		t.Fatal("下单期间被 Purge，仍发出了证书")
	}
	m.mu.Lock()
	entries, is := len(m.entries), m.issuer
	m.mu.Unlock()
	if entries != 0 {
		t.Fatalf("下单期间被 Purge，仍留着 %d 个条目", entries)
	}
	if is != nil {
		t.Fatal("下单期间被 Purge，账户又挂了回去")
	}
	if _, err := os.Stat(filepath.Join(dir, "certs", dirName(id))); !os.IsNotExist(err) {
		t.Fatalf("下单期间被 Purge，刚写的证书目录还在：%v", err)
	}
}
