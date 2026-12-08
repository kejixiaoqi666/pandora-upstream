package kernel

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func TestFlessRelayStrictConfig(t *testing.T) {
	for _, role := range []string{"entry", "owner"} {
		for _, field := range []string{"", "role", "address", "cert_path", "key_path", "ca_path", "peer_pins", "unknown", "server_name", "mapped_wildcard", "public_port"} {
			t.Run(role+"/"+field, func(t *testing.T) {
				cfg := map[string]any{"role": role, "address": "127.0.0.1:24444", "cert_path": "/test/relay-cert.pem", "key_path": "/test/relay-key.pem", "ca_path": "/test/relay-ca.pem", "peer_pins": []string{strings.Repeat("01", 32)}}
				if role == "entry" {
					cfg["server_name"] = "owner.example.test"
				}
				switch field {
				case "":
				case "unknown":
					cfg[field] = true
				case "server_name":
					if role == "entry" {
						delete(cfg, field)
					} else {
						cfg[field] = "unexpected.example.test"
					}
				case "mapped_wildcard":
					cfg["address"] = "[::ffff:0.0.0.0]:24444"
				case "public_port":
					cfg["address"] = "127.0.0.1:443"
				default:
					cfg[field] = nil
				}
				spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Port: 443, Raw: map[string]any{"topology": "asymmetric", "scope": strings.Repeat("01", 16), "relay": cfg}}}
				parsed, err := parseFlessRelay(spec)
				if (err == nil) != (field == "") {
					t.Fatalf("配置校验=%v", err)
				}
				if field == "" && (parsed == nil || parsed.Role != role) {
					t.Fatal("合法配置未保留角色")
				}
			})
		}
	}
}

func TestFlessRelayStartupFailureClosesPublicListener(t *testing.T) {
	for _, mode := range []string{"certificate", "bind"} {
		t.Run(mode, func(t *testing.T) {
			occupied, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer occupied.Close()
			ownerConfig, _ := flessRelayPKI(t, occupied.Addr().String())
			if mode == "certificate" {
				ownerConfig["key_path"] = "/nonexistent/relay-key.pem"
			}
			raw, _, _ := anyTLSRealityRaw(t, "decoy.example.test:443")
			raw["wire_version"], raw["topology"], raw["scope"], raw["relay"] = 1, "asymmetric", strings.Repeat("01", 16), ownerConfig
			spec := InboundSpec{Config: core.InboundConfig{Protocol: "fless", Listen: "127.0.0.1", Port: 443, Raw: raw}}
			listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(reservePort(t))))
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			value, err := newFlessAdapter(spec)
			if err != nil {
				t.Fatal(err)
			}
			a := value.(*flessAdapter)
			defer a.Close()
			startErr := a.startOn(t.Context(), spec, AdapterHooks{DataPlane: flessLivePlane{}}, listener)
			if startErr == nil {
				t.Fatal("内部链启动失败未拒绝整个入站")
			}
			if mode == "bind" {
				var inUse *PortInUseError
				if !errors.As(startErr, &inUse) || inUse.Port != occupied.Addr().(*net.TCPAddr).Port || inUse.L4 != "tcp" {
					t.Fatalf("内部链端口冲突没有标记实际端口：%v", startErr)
				}
			}
			closed := make(chan struct{})
			go func() { _ = a.Close(); close(closed) }()
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("启动失败清理未完成")
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String()); err == nil {
				_ = conn.Close()
				t.Fatal("失败后公开入口仍开放")
			}
			if conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", occupied.Addr().String()); err != nil {
				t.Fatal("失败清理影响了其它监听：", err)
			} else {
				_ = conn.Close()
			}
			if liveSessionsOf(a) != 0 {
				t.Fatal("失败后遗留用户会话")
			}
		})
	}
}

func TestFlessRelayOwnerPortClaims(t *testing.T) {
	for _, role := range []string{"entry", "owner"} {
		keys := inboundPortKeys(&core.InboundConfig{Protocol: "fless", Port: 443, Raw: map[string]any{"relay": map[string]any{"role": role, "address": "127.0.0.1:24444"}}})
		want := 1
		if role == "owner" {
			want = 2
		}
		if len(keys) != want || keys[0] != (portKey{443, "tcp"}) {
			t.Fatalf("%s端口登记=%v", role, keys)
		}
		if role == "owner" && keys[1] != (portKey{24444, "tcp"}) {
			t.Fatal("内部监听没有登记")
		}
	}
}
