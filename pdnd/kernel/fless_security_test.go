package kernel

import (
	"context"
	"encoding/base64"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/outbound"
	M "github.com/sagernet/sing/common/metadata"
)

// 开启首写分写也必须独立验证上下行安全参数，错误不能到达业务目标。
func verifyFlessFragmentRejectsInvalidSecurity(t *testing.T, settings map[string]any, dialer outbound.Dialer) {
	t.Helper()
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	for _, direction := range []string{"up", "down"} {
		for _, field := range []string{"public_key", "short_id", "server_name"} {
			options := make(map[string]any, len(settings))
			for k, v := range settings {
				options[k] = v
			}
			endpoint := options
			if direction == "down" {
				endpoint = make(map[string]any)
				for k, v := range settings["downlink"].(map[string]any) {
					endpoint[k] = v
				}
				options["downlink"] = endpoint
			}
			switch field {
			case "public_key":
				key := make([]byte, 32)
				key[0] = 9
				endpoint[field] = base64.RawURLEncoding.EncodeToString(key)
			case "short_id":
				endpoint[field] = "ffffffffffffffff"
			case "server_name":
				endpoint[field] = "wrong.example.test"
			}
			client, err := outbound.New(outbound.Options{Type: "fless", Tag: "negative", Settings: options, Dialer: dialer})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			conn, dialErr := client.DialTCP(ctx, M.ParseSocksaddr(target.Addr().String()))
			if conn != nil {
				_ = conn.Close()
			}
			cancel()
			_ = client.Close()
			if dialErr == nil {
				t.Fatalf("分写开启后%s/%s错误仍能建目标", direction, field)
			}
		}
	}
	_ = target.(*net.TCPListener).SetDeadline(time.Now().Add(20 * time.Millisecond))
	conn, err := target.Accept()
	if conn != nil {
		_ = conn.Close()
	}
	if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatalf("错误安全参数到达目标或无法检查：%v", err)
	}
}
