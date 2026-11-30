package kernel

import (
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestFrawCredentialReplacementRevokesOldSession(t *testing.T) {
	value, err := newFrawAdapter(InboundSpec{})
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*frawAdapter)
	defer a.Close()
	old := core.User{ID: 9911, UUID: "old-public-fraw-fixture"}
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
	updated.UUID = "new-public-fraw-fixture"
	if err := a.UpsertUsers([]core.User{updated}); err != nil {
		t.Fatal(err)
	}
	if password, active := a.signalUser("9911"); !active || password != updated.UUID {
		t.Fatal("信令凭据没有更新")
	}
	_ = right.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := right.Read(make([]byte, 1)); err == nil {
		t.Fatal("替换凭据后旧会话仍可读取")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("替换凭据没有主动关闭旧会话")
	}
}

func TestFrawRejectsDuplicateUserBatch(t *testing.T) {
	value, err := newFrawAdapter(InboundSpec{})
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*frawAdapter)
	defer a.Close()
	if err := a.UpsertUsers([]core.User{{ID: 9911, UUID: "one-public-fixture"}, {ID: 9911, UUID: "two-public-fixture"}}); err == nil {
		t.Fatal("重复用户ID被接受")
	}
	if len(a.users) != 0 {
		t.Fatal("拒绝批次仍写入用户表")
	}
}
