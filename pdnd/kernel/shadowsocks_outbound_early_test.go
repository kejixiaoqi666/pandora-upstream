package kernel

// Shadowsocks 出站（链式中转到落地用的那个）交出去的连接，要像普通 net.Conn 一样
// 经得起转发的用法：一个 goroutine 读、另一个 goroutine 写，谁先谁后都行。
// 落地用真的 NativeCore 入站（经典 AEAD 与 SS2022 各一个）。

import (
	"context"
	"encoding/base64"
	"io"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

// ssOutboundLandings 起经典 AEAD 与 SS2022 两个落地（都把流量送到 target），返回各自的出站配置。
func ssOutboundLandings(t *testing.T, target net.Addr) map[string]map[string]any {
	t.Helper()
	classicUser := core.User{ID: 7400, UUID: "ss-outbound-classic"}
	_, classicPort, _ := startLifecycleCore(t, lifecycleProto{name: "shadowsocks", raw: map[string]any{"method": "aes-128-gcm"}}, []core.User{classicUser})

	const method2022 = "2022-blake3-aes-128-gcm"
	user2022 := core.User{ID: 7401, UUID: "ss-outbound-2022"}
	a := startSS2022Adapter(t, method2022, &vlessTestPlane{target: socksAddr(target)}, nil, user2022)
	psks := ss2022TestClientPSKs(a, user2022.UUID)

	return map[string]map[string]any{
		"aes-128-gcm": {
			"server": "127.0.0.1", "server_port": float64(classicPort),
			"method": "aes-128-gcm", "password": classicUser.UUID,
		},
		method2022: {
			"server": "127.0.0.1", "server_port": float64(a.listener.Addr().(*net.TCPAddr).Port),
			"method":   method2022,
			"password": base64.StdEncoding.EncodeToString(psks[0]) + ":" + base64.StdEncoding.EncodeToString(psks[1]),
		},
	}
}

func dialSSOutbound(t *testing.T, settings map[string]any, target net.Addr) net.Conn {
	t.Helper()
	out, err := outbound.New(outbound.Options{Tag: "ss-early", Type: "shadowsocks", Settings: settings, Dialer: outbound.NewDirect("ss-early-dialer", outbound.StrategyPreferIPv4, nil)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	conn, err := out.DialTCP(context.Background(), socksAddr(target))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// 转发两个方向同时开工：读方向先阻塞在读落地的响应上，写方向随后发出第一段数据。
// SS2022 的客户端在第一次写时记下请求 salt、第一次读时核对它，两边没有同步；
// 这条用例靠 -race 守着出站自己把这一步串起来。
func TestShadowsocksOutboundConcurrentFirstReadAndWrite(t *testing.T) {
	target := startNamedEcho(t, "greet:")
	for method, settings := range ssOutboundLandings(t, target) {
		t.Run(method, func(t *testing.T) {
			conn := dialSSOutbound(t, settings, target)
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

			const want = "greet:ping"
			got := make(chan string, 1)
			readErr := make(chan error, 1)
			go func() {
				buf := make([]byte, len(want))
				if _, err := io.ReadFull(conn, buf); err != nil {
					readErr <- err
					return
				}
				got <- string(buf)
			}()
			// 让读方向先进到「等落地响应」里，再写第一段数据。
			time.Sleep(50 * time.Millisecond)
			if _, err := conn.Write([]byte("ping")); err != nil {
				t.Fatal(err)
			}
			select {
			case s := <-got:
				if s != want {
					t.Fatalf("回程 %q，应为 %q", s, want)
				}
			case err := <-readErr:
				t.Fatalf("读回程：%v", err)
			}
		})
	}
}

// 目标先说话（SMTP、FTP、MySQL 的问候）：客户端一个字节不发，也要能收到目标的第一段数据。
// 握手请求只跟着第一次写发出去的话，落地永远收不到请求、不会去连目标。
func TestShadowsocksOutboundTargetSpeaksFirst(t *testing.T) {
	target := startNamedEcho(t, "220 greeting")
	for method, settings := range ssOutboundLandings(t, target) {
		t.Run(method, func(t *testing.T) {
			conn := dialSSOutbound(t, settings, target)
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			buf := make([]byte, len("220 greeting"))
			if _, err := io.ReadFull(conn, buf); err != nil {
				t.Fatalf("客户端不发数据时收不到目标的问候：%v", err)
			}
			if string(buf) != "220 greeting" {
				t.Fatalf("问候 %q", buf)
			}
		})
	}
}
