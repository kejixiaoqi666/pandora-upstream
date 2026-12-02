// Package sniff 从客户端最先发来的字节里认出应用层协议和目标域名（批 1d-1）。
//
// 只看连接开头：TLS ClientHello 的 SNI、HTTP/1 请求的 Host、BitTorrent 握手；UDP 看 QUIC Initial（quic.go）。
// 结果只用于选出站和访问留证，调用方不能拿它改写目标地址：SNI、Host 都由客户端自己填，
// 改写目标等于让客户端指定节点去连哪里。
package sniff

import (
	"bytes"
	"net/netip"
	"strings"
)

// 应用层协议名，与路由 app_protocol 匹配器的取值一致。
const (
	TLS        = "tls"
	HTTP       = "http"
	BitTorrent = "bittorrent"
)

// MaxBytes 是嗅探最多看的字节数：一条最大的 TLS 记录（16 KiB 正文加 5 字节头）再留些余量。
// 攒到这么多还认不全就放弃，按已知信息选出站。
const MaxBytes = 18 << 10

// Result 是一次嗅探的结论。Protocol 为空表示没认出；Domain 为空表示没拿到域名
// （没有 SNI、Host 是 IP 字面量或不合法）。
type Result struct {
	Protocol string
	Domain   string
}

// Sniff 看客户端最先发来的字节 b。done 为假表示还要更多数据才能下结论（调用方继续攒，
// 攒到 MaxBytes 或超时就按当前结果办）。b 不会被修改或留用。
func Sniff(b []byte) (r Result, done bool) {
	if len(b) == 0 {
		return Result{}, false
	}
	switch b[0] {
	case 0x16:
		return sniffTLS(b)
	case 19:
		return sniffBitTorrent(b)
	default:
		return sniffHTTP(b)
	}
}

const btHeader = "\x13BitTorrent protocol"

func sniffBitTorrent(b []byte) (Result, bool) {
	n := min(len(b), len(btHeader))
	if string(b[:n]) != btHeader[:n] {
		return Result{}, true
	}
	if n < len(btHeader) {
		return Result{}, false
	}
	return Result{Protocol: BitTorrent}, true
}

// sniffTLS 认 TLS 记录层里的 ClientHello。握手消息可能跨多条记录，按记录把正文拼起来再解析。
func sniffTLS(b []byte) (Result, bool) {
	if len(b) < 3 {
		return Result{}, false
	}
	// 记录版本的高字节总是 3（SSL 3.0 / TLS 1.x）。
	if b[1] != 3 {
		return Result{}, true
	}
	tls := Result{Protocol: TLS}
	var hs []byte
	for len(b) > 0 {
		if len(b) < 5 {
			return tls, false
		}
		if b[0] != 0x16 || b[1] != 3 {
			// 握手还没拼完就来了别的记录，不是正常的 ClientHello。
			return tls, true
		}
		n := int(b[3])<<8 | int(b[4])
		if n == 0 || n > 1<<14+256 {
			return tls, true
		}
		if len(b) < 5+n {
			hs = append(hs, b[5:]...)
			break
		}
		hs = append(hs, b[5:5+n]...)
		b = b[5+n:]
	}
	domain, done := parseClientHello(hs)
	if !done {
		return tls, false
	}
	tls.Domain = domain
	return tls, true
}

// reader 是只进不退的字节读取器，越界时置 bad 并之后都返回空值。
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) take(n int) []byte {
	if r.bad || n < 0 || len(r.b) < n {
		r.bad = true
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *reader) u8() int {
	v := r.take(1)
	if v == nil {
		return 0
	}
	return int(v[0])
}

func (r *reader) u16() int {
	v := r.take(2)
	if v == nil {
		return 0
	}
	return int(v[0])<<8 | int(v[1])
}

// parseClientHello 解析握手消息，取 server_name 扩展里的 host_name。
// done 为假表示消息还没收全；收全了但格式不对、没有 SNI 都返回空域名。
func parseClientHello(hs []byte) (domain string, done bool) {
	if len(hs) < 4 {
		return "", false
	}
	if hs[0] != 1 { // 不是 ClientHello
		return "", true
	}
	n := int(hs[1])<<16 | int(hs[2])<<8 | int(hs[3])
	if n > MaxBytes {
		return "", true
	}
	if len(hs) < 4+n {
		return "", false
	}
	r := &reader{b: hs[4 : 4+n]}
	r.take(2 + 32)  // 版本、随机数
	r.take(r.u8())  // 会话 ID
	r.take(r.u16()) // 密码套件
	r.take(r.u8())  // 压缩方法
	ext := &reader{b: r.take(r.u16())}
	if r.bad {
		return "", true
	}
	for len(ext.b) > 0 && !ext.bad {
		typ := ext.u16()
		data := ext.take(ext.u16())
		if ext.bad || typ != 0 { // 0 = server_name
			continue
		}
		list := &reader{b: data}
		names := &reader{b: list.take(list.u16())}
		for len(names.b) > 0 && !names.bad {
			kind := names.u8()
			name := names.take(names.u16())
			if !names.bad && kind == 0 { // 0 = host_name
				return normalizeDomain(string(name)), true
			}
		}
		return "", true
	}
	return "", true
}

var httpMethods = []string{"GET ", "POST ", "HEAD ", "PUT ", "DELETE ", "OPTIONS ", "CONNECT ", "PATCH ", "TRACE "}

// sniffHTTP 认 HTTP/1 请求：开头是已知方法，再在请求头里找 Host。
func sniffHTTP(b []byte) (Result, bool) {
	matched := false
	for _, m := range httpMethods {
		k := min(len(b), len(m))
		if string(b[:k]) != m[:k] {
			continue
		}
		if k < len(m) {
			return Result{}, false // 方法名还没收全
		}
		matched = true
		break
	}
	if !matched {
		return Result{}, true
	}
	r := Result{Protocol: HTTP}
	rest := b
	first := true
	for {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			return r, false // 这一行还没收全
		}
		line := strings.TrimRight(string(rest[:i]), "\r")
		rest = rest[i+1:]
		if first {
			first = false
			continue
		}
		if line == "" {
			return r, true // 请求头结束，没有 Host
		}
		name, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(name), "host") {
			r.Domain = normalizeDomain(hostOnly(strings.TrimSpace(value)))
			return r, true
		}
	}
}

// hostOnly 去掉 Host 里的端口；[v6] 字面量原样返回（随后按 IP 字面量丢弃）。
func hostOnly(h string) string {
	if strings.HasPrefix(h, "[") {
		return h
	}
	if i := strings.LastIndexByte(h, ':'); i >= 0 && strings.Count(h, ":") == 1 {
		return h[:i]
	}
	return h
}

// normalizeDomain 把嗅到的名字规整成小写域名；IP 字面量、超长或含非法字符的返回空。
func normalizeDomain(s string) string {
	s = strings.ToLower(strings.TrimSuffix(s, "."))
	if s == "" || len(s) > 253 {
		return ""
	}
	if _, err := netip.ParseAddr(strings.Trim(s, "[]")); err == nil {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' {
			continue
		}
		return ""
	}
	return s
}
