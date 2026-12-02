package kernel

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"time"

	"github.com/aegispanel/nodeagent/kernel/base"
	M "github.com/sagernet/sing/common/metadata"
)

type flessIdentityKey struct{}

func flessTopology(raw map[string]any) (string, [16]byte, error) {
	var scope [16]byte
	topology := "standard"
	if value, exists := raw["topology"]; exists {
		text, ok := value.(string)
		if !ok || (text != "standard" && text != "asymmetric") {
			return "", scope, errors.New("fless topology 不合法")
		}
		topology = text
	}
	if topology == "standard" {
		if _, exists := raw["scope"]; exists {
			return "", scope, errors.New("standard 不接受非对称scope")
		}
		return topology, scope, nil
	}
	value, ok := raw["scope"].(string)
	decoded, err := hex.DecodeString(value)
	if !ok || err != nil || len(decoded) != len(scope) {
		return "", scope, errors.New("非对称scope必须为32位十六进制")
	}
	copy(scope[:], decoded)
	if scope == [16]byte{} {
		return "", scope, errors.New("非对称scope不能为空")
	}
	return topology, scope, nil
}

func (a *flessAdapter) flessPasswordByID(id int64) (string, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.closed {
		return "", false
	}
	for password, user := range a.users {
		if user.ID == id {
			return password, true
		}
	}
	return "", false
}

func (a *flessAdapter) revokeFlessUsers(ids []int64) {
	a.sessions.revoke(ids)
	a.mu.RLock()
	server := a.asymmetric
	a.mu.RUnlock()
	if server != nil {
		for _, id := range ids {
			server.Revoke(id)
		}
	}
}

func (a *flessAdapter) handleFlessLogical(ctx context.Context, id int64, conn net.Conn) {
	defer conn.Close()
	// 绑定票据身份，内层AnyTLS仍按当前UUID独立认证；目标处理处强制二者一致。
	ctx = context.WithValue(ctx, flessIdentityKey{}, id)
	ctx = context.WithValue(ctx, flessOuterKey{}, conn)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	source := M.SocksaddrFromNet(conn.RemoteAddr()).Unwrap()
	if err := a.service.NewConnection(ctx, conn, source, nil); err != nil {
		a.connErr.conn(StageSession, conn, base.MarkConnError(base.ConnErrAuth, err))
	}
}
