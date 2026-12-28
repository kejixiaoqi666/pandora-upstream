package kernel

// Hysteria2 / TUIC 每用户在途 UDP 会话上限（udp_session_quota.go）经真入站、真客户端的接线：
// 上限调成 1，第一个会话放行；到上限后新会话被拒（OnConnError 的 limit 分类），旧会话不受影响；
// 关掉第一个后名额归还、在途表清空；之后新会话放行。被拒靠日志出口收到的 limit 一条来判，不等超时。
// 用户与口令全是虚构的。

import (
	"context"
	"log/slog"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/kernel/base"
)

// qoLimitHandler 把连接失败日志里 limit 分类的那几条报进通道。
type qoLimitHandler struct{ limit chan struct{} }

func (h qoLimitHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h qoLimitHandler) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "category" && a.Value.String() == base.ConnErrLimit {
			select {
			case h.limit <- struct{}{}:
			default:
			}
			return false
		}
		return true
	})
	return nil
}

func (h qoLimitHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h qoLimitHandler) WithGroup(string) slog.Handler      { return h }

func qoUDPQuota(t *testing.T, a Adapter) *udpSessionQuota {
	t.Helper()
	switch v := a.(type) {
	case *hysteria2Adapter:
		return &v.udpQuota
	case *tuicAdapter:
		return &v.udpQuota
	}
	t.Fatalf("adapter=%T 没有 UDP 会话名额", a)
	return nil
}

func qoQuotaInUse(q *udpSessionQuota) (int, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	total := 0
	for _, n := range q.byUser {
		total += n
	}
	return len(q.byUser), total
}

func TestQUICUDPSessionQuotaWiring(t *testing.T) {
	for i, proto := range qoQUICProtos {
		t.Run(proto, func(t *testing.T) {
			t.Parallel()
			qoCheckUDPSessionQuota(t, proto, int64(7620+i))
		})
	}
}

func qoCheckUDPSessionQuota(t *testing.T, proto string, userID int64) {
	ctx := context.Background()
	limit := make(chan struct{}, 1)
	echo := startUDPWiringEcho(t)
	target := M.SocksaddrFromNet(echo.addr())
	user := qoQUICUser(userID)
	_, adapter, port := qoStartQUICCore(t, proto, user, slog.New(qoLimitHandler{limit: limit}))
	q := qoUDPQuota(t, adapter)
	q.mu.Lock()
	q.limit = 1
	q.mu.Unlock()

	// 每个会话各开一个客户端：hy2 的 UDP 会话没有关闭报文，关会话要关它所在的 QUIC 连接。
	firstClient, _ := qoNewQUICClient(t, proto, port, user)
	first, err := firstClient.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := deviceWiringUDPEcho(first, target, echo.nextPayload()); err != nil {
		t.Fatalf("上限 1 时第一个 UDP 会话不通：%v", err)
	}
	if users, n := qoQuotaInUse(q); users != 1 || n != 1 {
		t.Fatalf("第一个会话后在途表 用户=%d 会话=%d，期望 1/1", users, n)
	}

	// 到上限：新会话被拒（报 limit），旧会话照常收发。
	secondClient, _ := qoNewQUICClient(t, proto, port, user)
	second, err := secondClient.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.WriteTo([]byte("over-limit"), target); err != nil {
		t.Fatal(err)
	}
	select {
	case <-limit:
	case <-time.After(5 * time.Second):
		t.Fatal("到上限后新 UDP 会话 5 秒内没被按 limit 拒掉")
	}
	if _, n := qoQuotaInUse(q); n != 1 {
		t.Fatalf("被拒的会话占了名额：在途=%d，期望 1", n)
	}
	if err := deviceWiringUDPEcho(first, target, echo.nextPayload()); err != nil {
		t.Fatalf("拒新会话时旧会话断了：%v", err)
	}
	_ = secondClient.CloseWithError(nil)

	// 关掉第一个：名额归还，在途表清空。
	_ = first.Close()
	_ = firstClient.CloseWithError(nil)
	if ok, why := waitFor(5*time.Second, func() (bool, string) {
		users, n := qoQuotaInUse(q)
		return users == 0 && n == 0, "在途表还有会话"
	}); !ok {
		t.Fatalf("关掉第一个会话后名额没归还：%s", why)
	}

	// 之后新会话放行。
	thirdClient, _ := qoNewQUICClient(t, proto, port, user)
	third, err := thirdClient.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := deviceWiringUDPEcho(third, target, echo.nextPayload()); err != nil {
		t.Fatalf("名额归还后新 UDP 会话不通：%v", err)
	}
}
