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
		{"ss2022", ChainExternal{"shadowsocks", json.RawMessage(`{"server":" a.example ","server_port":8388,"method":"2022-BLAKE3-AES-128-GCM","password":"k"}`)},
			`{"settings":{"method":"2022-blake3-aes-128-gcm","password":"k","server":"a.example","server_port":8388},"type":"shadowsocks"}`},
		{"ss 别名", ChainExternal{"ss", json.RawMessage(`{"server":"1.2.3.4","server_port":1,"method":"aes-256-gcm","password":"p"}`)},
			`{"settings":{"method":"aes-256-gcm","password":"p","server":"1.2.3.4","server_port":1},"type":"shadowsocks"}`},
		{"socks5 无认证", ChainExternal{"socks5", json.RawMessage(`{"server":"b.example","server_port":1080,"username":"","password":null}`)},
			`{"settings":{"server":"b.example","server_port":1080},"type":"socks"}`},
		{"https", ChainExternal{"http", json.RawMessage(`{"server":"c.example","server_port":443,"tls":true,"sni":"d.example","insecure":false,"username":"u","password":"p"}`)},
			`{"settings":{"insecure":false,"password":"p","server":"c.example","server_port":443,"sni":"d.example","tls":true,"username":"u"},"type":"http"}`},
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
		{"vless 节点端不能拨", ChainExternal{"vless", json.RawMessage(`{"server":"a","server_port":1}`)}, "类型不支持"},
		{"缺端口", ChainExternal{"socks", json.RawMessage(`{"server":"a"}`)}, "缺少 server_port"},
		{"端口越界", ChainExternal{"socks", json.RawMessage(`{"server":"a","server_port":70000}`)}, "端口"},
		{"端口小数", ChainExternal{"socks", json.RawMessage(`{"server":"a","server_port":1.5}`)}, "端口"},
		{"不认识的键", ChainExternal{"socks", json.RawMessage(`{"server":"a","server_port":1,"send_through":"1.1.1.1"}`)}, "不认识"},
		{"弱加密", ChainExternal{"shadowsocks", json.RawMessage(`{"server":"a","server_port":1,"method":"rc4-md5","password":"p"}`)}, "加密方式"},
		{"空密码", ChainExternal{"shadowsocks", json.RawMessage(`{"server":"a","server_port":1,"method":"aes-128-gcm","password":""}`)}, "缺少 password"},
		{"地址带路径", ChainExternal{"http", json.RawMessage(`{"server":"a/b","server_port":1}`)}, "域名或 IP"},
		{"无 TLS 填 SNI", ChainExternal{"http", json.RawMessage(`{"server":"a","server_port":1,"sni":"x"}`)}, "SNI"},
		{"NUL", ChainExternal{"socks", json.RawMessage(`{"server":"a\u0000","server_port":1}`)}, "空字符"},
		{"不是对象", ChainExternal{"socks", json.RawMessage(`[1]`)}, "JSON 对象"},
		{"类型错", ChainExternal{"http", json.RawMessage(`{"server":"a","server_port":1,"tls":"yes"}`)}, "true 或 false"},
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
