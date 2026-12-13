package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 外部落地出站的校验：只收入口节点能拨的类型与白名单键，规范化后存库。
func TestValidateChainExternal(t *testing.T) {
	ok := []struct {
		name string
		in   ChainExternal
		want string
	}{
		{"ss2022", ChainExternal{"shadowsocks", json.RawMessage(`{"server":" a.example ","server_port":8388,"method":"2022-BLAKE3-AES-128-GCM","password":"AQEBAQEBAQEBAQEBAQEBAQ=="}`)},
			`{"settings":{"method":"2022-blake3-aes-128-gcm","password":"AQEBAQEBAQEBAQEBAQEBAQ==","server":"a.example","server_port":8388},"type":"shadowsocks"}`},
		{"ss 别名", ChainExternal{"ss", json.RawMessage(`{"server":"192.0.2.1","server_port":1,"method":"aes-256-gcm","password":"p"}`)},
			`{"settings":{"method":"aes-256-gcm","password":"p","server":"192.0.2.1","server_port":1},"type":"shadowsocks"}`},
		{"socks5 无认证", ChainExternal{"socks5", json.RawMessage(`{"server":"b.example","server_port":1080,"username":"","password":null}`)},
			`{"settings":{"server":"b.example","server_port":1080},"type":"socks"}`},
		{"https", ChainExternal{"http", json.RawMessage(`{"server":"c.example","server_port":443,"tls":true,"sni":"d.example","insecure":false,"username":"u","password":"p"}`)},
			`{"settings":{"password":"p","server":"c.example","server_port":443,"sni":"d.example","tls":true,"username":"u"},"type":"http"}`},
		{"vless reality vision", ChainExternal{"vless", json.RawMessage(`{"server":"v.example","server_port":443,"uuid":"0F8E2A54-1B2C-4D3E-8F9A-0B1C2D3E4F5A","flow":"xtls-rprx-vision","sni":"www.example.com","fingerprint":"Chrome","reality_public_key":"AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA","reality_short_id":"AB12"}`)},
			`{"settings":{"fingerprint":"chrome","flow":"xtls-rprx-vision","reality_public_key":"AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA","reality_short_id":"ab12","server":"v.example","server_port":443,"sni":"www.example.com","uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a"},"type":"vless"}`},
		{"vless 明文", ChainExternal{"vless", json.RawMessage(`{"server":"v.example","server_port":80,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","flow":""}`)},
			`{"settings":{"server":"v.example","server_port":80,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a"},"type":"vless"}`},
		{"vmess tls alpn 文本", ChainExternal{"vmess", json.RawMessage(`{"server":"m.example","server_port":443,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","security":"AUTO","alter_id":0,"tls":true,"alpn":"h2, http/1.1"}`)},
			`{"settings":{"alpn":["h2","http/1.1"],"security":"auto","server":"m.example","server_port":443,"tls":true,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a"},"type":"vmess"}`},
		{"trojan", ChainExternal{"trojan", json.RawMessage(`{"server":"t.example","server_port":443,"password":"p w","sni":"t.example","insecure":false}`)},
			`{"settings":{"password":"p w","server":"t.example","server_port":443,"sni":"t.example"},"type":"trojan"}`},
	}
	for _, c := range ok {
		got, err := validateChainExternal(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s: got %s err %v，期望 %s", c.name, got, err, c.want)
		}
	}
	bad := []struct {
		name string
		in   ChainExternal
		msg  string
	}{
		{"节点端不能拨的类型", ChainExternal{"wireguard", json.RawMessage(`{"server":"a","server_port":1}`)}, "类型不支持"},
		{"uuid 错", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"abc"}`)}, "uuid"},
		{"vision 无 TLS", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","flow":"xtls-rprx-vision"}`)}, "flow"},
		{"未知 flow", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","flow":"xtls-rprx-direct","tls":true}`)}, "flow"},
		{"传输方式", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","network":"ws"}`)}, "不认识"},
		{"reality 缺 sni", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","reality_public_key":"AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA"}`)}, "sni"},
		{"reality 公钥空白", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","reality_public_key":" ","sni":" "}`)}, "reality_public_key"},
		{"reality 公钥短", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","reality_public_key":"AQID","sni":"x"}`)}, "32 字节"},
		{"reality 与 tls", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","reality_public_key":"AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA","sni":"x","tls":true}`)}, "二选一"},
		{"short_id 奇数位", ChainExternal{"trojan", json.RawMessage(`{"server":"a","server_port":1,"password":"p","reality_public_key":"AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA","sni":"x","reality_short_id":"abc"}`)}, "short_id"},
		{"只有 short_id", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","reality_short_id":"ab"}`)}, "reality_public_key"},
		{"vless 无 TLS 填 sni", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","sni":"x"}`)}, "没开 TLS"},
		{"指纹不认识", ChainExternal{"trojan", json.RawMessage(`{"server":"a","server_port":1,"password":"p","fingerprint":"opera"}`)}, "指纹"},
		{"vmess alter_id", ChainExternal{"vmess", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","alter_id":64}`)}, "alter_id"},
		{"vmess 加密", ChainExternal{"vmess", json.RawMessage(`{"server":"a","server_port":1,"uuid":"0f8e2a54-1b2c-4d3e-8f9a-0b1c2d3e4f5a","security":"aes-128-cfb"}`)}, "加密"},
		{"alpn 非文本", ChainExternal{"trojan", json.RawMessage(`{"server":"a","server_port":1,"password":"p","alpn":[1]}`)}, "alpn"},
		{"trojan 跳过证书校验", ChainExternal{"trojan", json.RawMessage(`{"server":"a","server_port":1,"password":"p","insecure":true}`)}, "证书校验"},
		{"已删的 anytls", ChainExternal{"anytls", json.RawMessage(`{"server":"a","server_port":1,"password":"p"}`)}, "类型不支持"},
		{"已删的 hy2", ChainExternal{"hy2", json.RawMessage(`{"server":"a","server_port":1,"password":"p"}`)}, "类型不支持"},
		{"缺端口", ChainExternal{"socks", json.RawMessage(`{"server":"a"}`)}, "缺少 server_port"},
		{"端口越界", ChainExternal{"socks", json.RawMessage(`{"server":"a","server_port":70000}`)}, "端口"},
		{"端口小数", ChainExternal{"socks", json.RawMessage(`{"server":"a","server_port":1.5}`)}, "端口"},
		{"不认识的键", ChainExternal{"socks", json.RawMessage(`{"server":"a","server_port":1,"send_through":"198.51.100.1"}`)}, "不认识"},
		{"弱加密", ChainExternal{"shadowsocks", json.RawMessage(`{"server":"a","server_port":1,"method":"rc4-md5","password":"p"}`)}, "加密方式"},
		{"空密码", ChainExternal{"shadowsocks", json.RawMessage(`{"server":"a","server_port":1,"method":"aes-128-gcm","password":""}`)}, "缺少 password"},
		{"地址带路径", ChainExternal{"http", json.RawMessage(`{"server":"a/b","server_port":1}`)}, "域名或 IP"},
		{"无 TLS 填 SNI", ChainExternal{"http", json.RawMessage(`{"server":"a","server_port":1,"sni":"x"}`)}, "SNI"},
		{"NUL", ChainExternal{"socks", json.RawMessage(`{"server":"a\u0000","server_port":1}`)}, "空字符"},
		{"不是对象", ChainExternal{"socks", json.RawMessage(`[1]`)}, "JSON 对象"},
		{"类型错", ChainExternal{"http", json.RawMessage(`{"server":"a","server_port":1,"tls":"yes"}`)}, "true 或 false"},
		{"跳过证书校验", ChainExternal{"http", json.RawMessage(`{"server":"a","server_port":443,"tls":true,"insecure":true}`)}, "证书校验"},
		{"回环", ChainExternal{"socks", json.RawMessage(`{"server":"127.0.0.1","server_port":1}`)}, "内网"},
		{"带方括号的 IPv6 内网", ChainExternal{"socks", json.RawMessage(`{"server":"[fd00::1]","server_port":1}`)}, "内网"},
		{"localhost 带点", ChainExternal{"socks", json.RawMessage(`{"server":"LOCALHOST.","server_port":1}`)}, "内网"},
		{"口令全空白", ChainExternal{"shadowsocks", json.RawMessage(`{"server":"a","server_port":1,"method":"aes-128-gcm","password":"  "}`)}, "缺少 password"},
		{"口令首尾空白", ChainExternal{"socks", json.RawMessage(`{"server":"a","server_port":1,"username":"u","password":" p"}`)}, "首尾"},
		{"2022 密钥坏", ChainExternal{"shadowsocks", json.RawMessage(`{"server":"a","server_port":1,"method":"2022-blake3-aes-128-gcm","password":"k"}`)}, "base64"},
		{"2022 chacha20 多段", ChainExternal{"shadowsocks", json.RawMessage(`{"server":"a","server_port":1,"method":"2022-blake3-chacha20-poly1305","password":"AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI=:AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI="}`)}, "一段"},
	}
	for _, c := range bad {
		_, err := validateChainExternal(c.in)
		if err == nil || !strings.Contains(errFieldMsg(err), c.msg) {
			t.Errorf("%s: 期望报错含 %q，实际 %v", c.name, c.msg, err)
		}
	}
}

func TestParseChainExternal(t *testing.T) {
	raw := `{"type":"socks","settings":{"server":"a","server_port":1}}`
	ext := parseChainExternal(&raw)
	if ext == nil || ext.Type != "socks" || string(ext.Settings) != `{"server":"a","server_port":1}` {
		t.Fatalf("读回不对：%+v", ext)
	}
	junk := `{"settings":{}}`
	if parseChainExternal(&junk) != nil || parseChainExternal(nil) != nil {
		t.Fatal("坏数据应读成 nil")
	}
	audit := chainExternalAudit(&raw)
	if audit["type"] != "socks" || audit["server"] != "a" || audit["password"] != nil {
		t.Fatalf("审计摘要不对：%v", audit)
	}
}

// errFieldMsg 取 422 错误里各字段的提示拼在一起，便于按文字断言。
func errFieldMsg(err error) string {
	var e *errs.Error
	if !errors.As(err, &e) {
		return err.Error()
	}
	parts := []string{e.Message}
	for _, v := range e.Fields {
		parts = append(parts, v)
	}
	return strings.Join(parts, "；")
}
