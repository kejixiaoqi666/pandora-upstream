package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestClientParamsValidate(t *testing.T) {
	ok := `{"transport":"TCP","client_multiplexing":"MULTIPLEXING_LOW","client_handshake_mode":"HANDSHAKE_NO_WAIT"}`
	if _, fields := Validate("mieru", 2999, json.RawMessage(ok)); len(fields) != 0 {
		t.Fatalf("合法的客户端参数被拒: %v", fields)
	}
	bad := `{"transport":"TCP","client_multiplexing":"HIGH"}`
	if _, fields := Validate("mieru", 2999, json.RawMessage(bad)); fields["protocol_config.client_multiplexing"] == "" {
		t.Fatalf("非法取值没报错: %v", fields)
	}
	other := `{"transport":"TCP","client_bbr_profile":"standard"}`
	if _, fields := Validate("mieru", 2999, json.RawMessage(other)); fields["protocol_config.client_bbr_profile"] == "" {
		t.Fatalf("别的协议的参数没报错: %v", fields)
	}
}

func TestMuxClientParams(t *testing.T) {
	mux := `"client_mux_protocol":"h2mux","client_mux_max_connections":14,"client_mux_padding":true`
	for _, tc := range []struct {
		name, typ, cfg string
		port           int
		wantField      string
	}{
		{"vmess", "vmess", `{"tls":0,"network":"tcp",` + mux + `}`, 10090, ""},
		{"vless 无流控", "vless", `{"tls":2,"network":"tcp",` + mux + `,` + parityRealitySettings() + `}`, 443, ""},
		{"trojan", "trojan", `{"tls":2,"network":"tcp",` + mux + `,` + parityRealitySettings() + `}`, 7446, ""},
		{"shadowsocks", "shadowsocks", `{"cipher":"aes-128-gcm",` + mux + `}`, 8388, ""},
		{"vless Vision 不能开", "vless", `{"tls":2,"network":"tcp","flow":"xtls-rprx-vision",` + mux + `,` + parityRealitySettings() + `}`, 443, "protocol_config.client_mux_protocol"},
		{"vless Vision 关着可以", "vless", `{"tls":2,"network":"tcp","flow":"xtls-rprx-vision","client_mux_protocol":"",` + parityRealitySettings() + `}`, 443, ""},
		{"协议取值", "vmess", `{"tls":0,"network":"tcp","client_mux_protocol":"mux.cool"}`, 10090, "protocol_config.client_mux_protocol"},
		{"连接数上限", "vmess", `{"tls":0,"network":"tcp","client_mux_protocol":"smux","client_mux_max_connections":65}`, 10090, "protocol_config.client_mux_max_connections"},
		{"别的协议没有", "hysteria2", `{"client_mux_protocol":"h2mux"}`, 443, "protocol_config.client_mux_protocol"},
		{"shadowsocks UoT 单开可以", "shadowsocks", `{"cipher":"aes-128-gcm","client_udp_over_tcp":true}`, 8388, ""},
		{"shadowsocks UoT 与多路复用不能同开", "shadowsocks", `{"cipher":"aes-128-gcm","client_udp_over_tcp":true,` + mux + `}`, 8388, "protocol_config.client_udp_over_tcp"},
		{"shadowsocks UoT 关着可以开复用", "shadowsocks", `{"cipher":"aes-128-gcm","client_udp_over_tcp":false,` + mux + `}`, 8388, ""},
		{"别的协议没有 UoT", "trojan", `{"tls":2,"network":"tcp","client_udp_over_tcp":true,` + parityRealitySettings() + `}`, 7446, "protocol_config.client_udp_over_tcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, fields := Validate(tc.typ, tc.port, json.RawMessage(tc.cfg))
			if tc.wantField == "" {
				for k, v := range fields {
					if strings.HasPrefix(k, "protocol_config.client_") {
						t.Fatalf("合法的复用参数被拒: %s=%s", k, v)
					}
				}
				return
			}
			if fields[tc.wantField] == "" {
				t.Fatalf("没在 %s 上报错: %v", tc.wantField, fields)
			}
		})
	}
}

func TestStripClientParams(t *testing.T) {
	doc := map[string]any{"transport": "tcp", "client_multiplexing": "MULTIPLEXING_LOW"}
	StripClientParams(doc)
	if _, has := doc["client_multiplexing"]; has || doc["transport"] == nil {
		t.Fatalf("strip: %v", doc)
	}
}

func TestCertModeSelfValidates(t *testing.T) {
	cfg := `{"network":"udp","cert_mode":"self"}`
	if _, fields := Validate("hysteria2", 443, json.RawMessage(cfg)); len(fields) != 0 {
		t.Fatalf("cert_mode=self 被拒: %v", fields)
	}
	bad := `{"network":"udp","cert_mode":"self","cert_path":"/a","key_path":"/b"}`
	if _, fields := Validate("hysteria2", 443, json.RawMessage(bad)); fields["protocol_config.cert_path"] == "" {
		t.Fatalf("self 带路径应报错: %v", fields)
	}
}
