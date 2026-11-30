package kernel

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/flesswire"
	"github.com/sagernet/sing/common/auth"
	M "github.com/sagernet/sing/common/metadata"
)

func TestFlessAsymmetricRejectsDifferentInnerIdentity(t *testing.T) {
	value, err := newFlessAdapter(InboundSpec{})
	if err != nil {
		t.Fatal(err)
	}
	a := value.(*flessAdapter)
	defer a.Close()
	if err := a.AddUsers([]core.User{{ID: 9901, UUID: "first-public-fixture"}, {ID: 9902, UUID: "second-public-fixture"}}); err != nil {
		t.Fatal(err)
	}
	recorder := newConnErrorRecorder()
	a.connErr = newConnErrorReporter(AdapterHooks{OnConnError: recorder.hook}, InboundSpec{}, "fless")
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ctx = auth.ContextWithUser(ctx, "second-public-fixture")
	ctx = context.WithValue(ctx, flessIdentityKey{}, int64(9901))
	ctx = context.WithValue(ctx, flessOuterKey{}, right)
	a.NewConnectionEx(ctx, right, M.ParseSocksaddr("192.0.2.1:12345"), M.ParseSocksaddr("target.example.test:443"), nil)
	if conn, err := flesswire.ConfirmStream(ctx, left); err == nil {
		_ = conn.Close()
		t.Fatal("票据用户与内层用户不一致仍可建目标")
	}
	recorder.wait(t, "fless", StageSession, "auth")
	if liveSessionsOf(a) != 0 {
		t.Fatal("身份不一致仍登记会话")
	}
}
