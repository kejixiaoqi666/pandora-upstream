package kernel

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	M "github.com/sagernet/sing/common/metadata"
)

// 回归：SS2022 入站在有活跃连接时，同 tag 带名单重建（改一个入站键、再改回来），每次重建后名单里的用户都要能建新连接。
// 曾经的线上症状是改配置后全体用户认证失败、恢复配置也不自愈，最后查明根因在面板（会话名单没跟配置对齐），内核没问题；
// 这条钉住内核这一侧。
func TestSS2022ReapplyWithUsersKeepsAuth(t *testing.T) {
	const method = "2022-blake3-aes-128-gcm"
	echo := startLifecycleEcho(t, false)
	allowLoopbackTargets(t)
	port := reserveTCPAndUDPPort(t)
	c := NewNativeCore(nil)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ipsk := ss2022TestIPSK(16)
	user := core.User{ID: 7001, UUID: "reapply-ss2022-user"}
	psks := [][]byte{ipsk, ss2022UserPSK(user.UUID, 16)}
	dest := M.SocksaddrFromNet(echo.addr())
	apply := func(step string, extra map[string]any) {
		raw := map[string]any{"method": method, "password": base64.StdEncoding.EncodeToString(ipsk)}
		for k, v := range extra {
			raw[k] = v
		}
		cfg := &core.InboundConfig{Tag: "reapply-ss2022", Protocol: "shadowsocks", Listen: "127.0.0.1", Port: port, Raw: raw}
		if err := c.ApplyInboundWithUsers(cfg, lifecycleAllowLoopback(), []core.User{user}); err != nil {
			t.Fatalf("%s: 应用入站：%v", step, err)
		}
	}
	check := func(step string) net.Conn {
		conn := ss2022DialClient(t, method, psks, fmt.Sprintf("127.0.0.1:%d", port), dest, nil)
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		if err := echoOnce(conn, step); err != nil {
			t.Fatalf("%s: 重建后名单里的用户应能连：%v", step, err)
		}
		_ = conn.SetDeadline(time.Time{})
		return conn
	}
	apply("首次", nil)
	// held 只为让第一次重建发生在旧入站还有活跃连接时；重建会关掉它（第二次重建前它已 EOF），它的去留不在这条用例的断言里。
	held := check("首次")
	defer held.Close()
	apply("加上限", map[string]any{"bandwidth_limit_mbps": float64(118)})
	check("加上限").Close()
	apply("去掉上限", nil)
	check("去掉上限").Close()
}
