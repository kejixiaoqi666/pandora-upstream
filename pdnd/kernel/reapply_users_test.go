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

// 12-01 线上故障回归：SS2022 入站在有活跃连接时，同 tag 带名单重建（加总带宽上限、再去掉），
// 每次重建后名单里的用户都要还能连上。线上症状：改配置后全体用户认证失败，恢复配置也不自愈，要重启。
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
	held := check("首次")
	defer held.Close()
	apply("加上限", map[string]any{"bandwidth_limit_mbps": float64(118)})
	check("加上限").Close()
	apply("去掉上限", nil)
	check("去掉上限").Close()
}
