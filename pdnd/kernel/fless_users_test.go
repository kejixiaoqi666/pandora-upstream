package kernel

import (
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestFlessRejectsConflictingIdentitiesAtomically(t *testing.T) {
	for _, users := range [][]core.User{
		{{ID: 0, UUID: "invalid-public-fixture"}},
		{{ID: 9901, UUID: "one-public-fixture"}, {ID: 9901, UUID: "two-public-fixture"}},
		{{ID: 9901, UUID: "same-public-fixture"}, {ID: 9902, UUID: "same-public-fixture"}},
	} {
		value, _ := newFlessAdapter(InboundSpec{})
		a := value.(*flessAdapter)
		if err := a.UpsertUsers(users); err == nil {
			t.Error("无效或冲突身份被接受")
		}
		if len(a.users) != 0 {
			t.Error("校验失败仍部分写入用户表")
		}
		_ = a.Close()
	}
	value, _ := newFlessAdapter(InboundSpec{})
	a := value.(*flessAdapter)
	defer a.Close()
	original := core.User{ID: 9901, UUID: "owned-public-fixture"}
	if err := a.AddUsers([]core.User{original}); err != nil {
		t.Fatal(err)
	}
	if err := a.UpsertUsers([]core.User{{ID: 9902, UUID: original.UUID}}); err == nil {
		t.Fatal("相同凭据可以转交给另一个用户")
	}
	if got, _ := a.lookupFlessUser(original.UUID); got.ID != original.ID {
		t.Fatal("凭据归属被覆盖")
	}
}

func TestFlessCredentialReplacementRevokesOldSession(t *testing.T) {
	value, err := newFlessAdapter(InboundSpec{})
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*flessAdapter)
	defer a.Close()
	old := core.User{ID: 9901, UUID: "old-public-fless-fixture"}
	if err := a.AddUsers([]core.User{old}); err != nil {
		t.Fatal(err)
	}
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	sess := a.sessions.open(old, a.sessions.epoch(), left)
	if sess == nil {
		t.Fatal("未能登记旧会话")
	}
	defer sess.close()
	updated := old
	updated.UUID = "new-public-fless-fixture"
	if err := a.UpsertUsers([]core.User{updated}); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.lookupFlessUser(old.UUID); ok {
		t.Error("旧凭据仍在用户表里")
	}
	if got, ok := a.lookupFlessUser(updated.UUID); !ok || got.ID != old.ID {
		t.Error("新凭据不可用")
	}
	_ = right.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := right.Read(make([]byte, 1)); err == nil {
		t.Fatal("替换凭据后旧会话仍可读取")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("替换凭据没有主动关闭旧会话")
	}
}
