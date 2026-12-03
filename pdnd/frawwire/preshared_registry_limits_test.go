package frawwire

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/transport/v5"
)

func TestPresharedRegistryGlobalActiveLimit(t *testing.T) {
	users := &presharedUsers{password: "public-limit-fixture"}
	_, opts := registryFixture(t, users)
	r, err := NewPresharedRegistry(t.Context(), strings.Repeat("01", 16), func(string) (string, bool) {
		return "public-limit-fixture", true
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	for i := range presharedActiveMax {
		if _, err := r.Prepare(t.Context(), fmt.Sprintf("public-user-%d", i), fmt.Sprintf("%032x", i+1), "controlled", time.Minute, opts); err != nil {
			t.Fatalf("第%d个真实准备失败：%v", i+1, err)
		}
	}
	if _, err := r.Prepare(t.Context(), "public-overflow", fmt.Sprintf("%032x", 1000), "controlled", time.Minute, opts); err == nil {
		t.Fatal("总活动名额超过128仍创建Peer")
	}
	r.mu.Lock()
	active, records := r.active, len(r.entries)
	r.mu.Unlock()
	if active != presharedActiveMax || records != presharedActiveMax {
		t.Fatalf("满额拒绝后活动/记录=%d/%d", active, records)
	}
	r.Revoke("public-user-0")
	if _, err := r.Prepare(t.Context(), "public-overflow", fmt.Sprintf("%032x", 1000), "controlled", time.Minute, opts); err != nil {
		t.Fatal("撤销未释放总活动名额：", err)
	}
	_ = r.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != 0 || len(r.entries) != 0 || len(r.perUser) != 0 {
		t.Fatal("满额准备表关闭后仍有状态")
	}
}

func TestPresharedRegistryRecordLimitDoesNotEvictLiveMarkers(t *testing.T) {
	users := &presharedUsers{password: "public-limit-fixture"}
	r, opts := registryFixture(t, users)
	// 只装配结束记号以确定性测试准入，不制造1024个真实网络对象。
	r.mu.Lock()
	for i := range presharedRegistryMax {
		r.entries[fmt.Sprintf("%032x", i+1)] = &presharedEntry{expires: time.Now().Add(time.Minute)}
	}
	r.mu.Unlock()
	session := fmt.Sprintf("%032x", presharedRegistryMax+1)
	if _, err := r.Prepare(t.Context(), "public-user-fixture", session, "controlled", time.Minute, opts); err == nil {
		t.Fatal("记录满额仍创建准备")
	}
	r.mu.Lock()
	records, active := len(r.entries), r.active
	// 仅让一个结束记号到期；Prepare必须清理它，而非淘汰其它仍有效的记号。
	r.entries[fmt.Sprintf("%032x", 1)].expires = time.Now().Add(-time.Second)
	r.mu.Unlock()
	if records != presharedRegistryMax || active != 0 {
		t.Fatal("满额拒绝改变了记录或活动数")
	}
	if _, err := r.Prepare(t.Context(), "public-user-fixture", session, "controlled", time.Minute, opts); err != nil {
		t.Fatal("已到期记号未释放记录名额：", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.entries) != presharedRegistryMax || r.active != 1 || r.entries[fmt.Sprintf("%032x", 2)] == nil {
		t.Fatal("准入丢弃了仍有效的重放记号或突破记录上限")
	}
}

type presharedBlockedNetwork struct {
	transport.Net
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (n *presharedBlockedNetwork) ListenUDP(network string, addr *net.UDPAddr) (transport.UDPConn, error) {
	n.once.Do(func() { close(n.entered); <-n.release })
	return n.Net.ListenUDP(network, addr)
}

func TestPresharedRegistryCancelDuringGatherDoesNotPublish(t *testing.T) {
	for _, action := range []string{"request", "revoke", "close"} {
		t.Run(action, func(t *testing.T) {
			users := &presharedUsers{password: "public-cancel-fixture"}
			r, opts := registryFixture(t, users)
			network := &presharedBlockedNetwork{Net: opts.Network, entered: make(chan struct{}), release: make(chan struct{})}
			opts.Network = network
			var release sync.Once
			unblock := func() { release.Do(func() { close(network.release) }) }
			defer unblock()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			type result struct {
				wire []byte
				err  error
			}
			done := make(chan result, 1)
			session := strings.Repeat("02", 16)
			go func() {
				wire, err := r.Prepare(ctx, "public-user-fixture", session, "controlled", time.Minute, opts)
				done <- result{wire, err}
			}()
			select {
			case <-network.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("没有进入真实候选socket准备")
			}
			var closed chan struct{}
			switch action {
			case "request":
				cancel()
			case "revoke":
				r.Revoke("public-user-fixture")
			case "close":
				closed = make(chan struct{})
				go func() { _ = r.Close(); close(closed) }()
				select {
				case <-r.ctx.Done():
				case <-time.After(time.Second):
					t.Fatal("Close没有取消准备表")
				}
			}
			unblock()
			select {
			case got := <-done:
				if got.err == nil || len(got.wire) != 0 {
					t.Fatal("候选收集中取消后仍发布描述")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("候选收集中取消未收尾")
			}
			if closed != nil {
				select {
				case <-closed:
				case <-time.After(time.Second):
					t.Fatal("Close未等待准备任务收尾")
				}
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.active != 0 || len(r.perUser) != 0 {
				t.Fatal("取消留下活动名额")
			}
			if entry := r.entries[session]; entry != nil && (entry.peer != nil || entry.cancel != nil || entry.user != "" || entry.credential != [32]byte{}) {
				t.Fatal("取消留下网络对象或凭据引用")
			}
		})
	}
}
