// Package sniff 从客户端最先发来的字节里认出应用层协议和目标域名，供分流规则的
// app_protocol 条件、以及目标只有 IP 时的域名条件使用（按需嗅探，见 kernel/sniff_conn.go、
// kernel/sniff_packet.go）。
//
// 只看连接开头：TCP 认 TLS ClientHello 的 SNI、HTTP/1 请求的 Host、BitTorrent 握手（Stream）；
// UDP 认 QUIC Initial 里 ClientHello 的 SNI（QUICSniffer，quic.go）。输入全是客户端可控的字节，
// 每个长度都先核对再取（reader），越界一律当作认不出，不 panic。
//
// 结果只用于选出站和访问留证，调用方不能拿它改写目标地址：SNI、Host 都由客户端自己填，
// 改写目标等于让客户端指定节点去连哪里。
package sniff

import (
	"bytes"
	"net/netip"
)

// 应用层协议名，与路由 app_protocol 匹配器的取值、面板的校验同一组。
const (
	TLS        = "tls"
	HTTP       = "http"
	QUIC       = "quic"
	BitTorrent = "bittorrent"
)

// Known 报告 name 是不是嗅探认得的应用层协议名（区分大小写，调用方先转小写）。
func Known(name string) bool {
	switch name {
	case TLS, HTTP, QUIC, BitTorrent:
		return true
	}
	return false
}

// MaxBytes 是 TCP 嗅探最多攒的字节数：一条最大的 TLS 明文记录（16 KiB 加 5 字节头）再留些余量。
// 攒到这么多还认不全就放弃，按已知信息选出站。
const MaxBytes = 18 << 10

// Result 是一次嗅探的结论。Protocol 为空表示没认出；Domain 为空表示没拿到域名
// （没有 SNI、Host 是 IP 字面量或不合法）。
type Result struct {
	Protocol string
	Domain   string
}

// Stream 看 TCP 客户端最先发来的字节 b（从连接开头算起的全部已收字节）。done 为假表示还要更多
// 数据才能下结论，调用方继续攒，攒到 MaxBytes 或超时就按当前结果办。done 为真之后再多给字节，
// 结论不变。b 不会被修改或留用。
func Stream(b []byte) (r Result, done bool) {
	if len(b) == 0 {
		return Result{}, false
	}
	switch b[0] {
	case recordHandshake:
		return streamTLS(b)
	case btHeader[0]:
		return streamBitTorrent(b)
	default:
		return streamHTTP(b)
	}
}

// btHeader 是 BitTorrent 对等握手的开头：协议名长度 19 加协议名（BEP 3）。
const btHeader = "\x13BitTorrent protocol"

func streamBitTorrent(b []byte) (Result, bool) {
	n := min(len(b), len(btHeader))
	if string(b[:n]) != btHeader[:n] {
		return Result{}, true
	}
	if n < len(btHeader) {
		return Result{}, false
	}
	return Result{Protocol: BitTorrent}, true
}

// TLS 记录层（RFC 8446 §5.1）。
const (
	recordHandshake = 0x16
	recordHeaderLen = 5
	// maxRecordLen 是明文记录正文的上限 2^14，ClientHello 不加密；多给 256 字节宽容一点。
	maxRecordLen = 1<<14 + 256
)

// streamTLS 认 TLS 记录里的 ClientHello。握手消息可能跨多条记录，按记录把正文拼起来；
// ClientHello 收全即下结论，不看后面的字节（客户端可能紧跟着发 0-RTT 早期数据）。
func streamTLS(b []byte) (Result, bool) {
	if len(b) < 2 {
		return Result{}, false
	}
	// 记录版本的高字节总是 3（SSL 3.0 / TLS 1.x）。
	if b[1] != 3 {
		return Result{}, true
	}
	r := Result{Protocol: TLS}
	var hs []byte
	for len(b) > 0 {
		if len(b) < recordHeaderLen {
			return r, false
		}
		if b[0] != recordHandshake || b[1] != 3 {
			// 握手还没拼完就来了别的记录，不是正常的 ClientHello。
			return r, true
		}
		n := int(b[3])<<8 | int(b[4])
		if n == 0 || n > maxRecordLen {
			return r, true
		}
		body := b[recordHeaderLen:min(len(b), recordHeaderLen+n)]
		b = b[recordHeaderLen+len(body):]
		if hs == nil {
			hs = body
		} else {
			// 限住容量，append 只会复制，不会写进调用方的 b。
			hs = append(hs[:len(hs):len(hs)], body...)
		}
		if domain, complete := clientHelloSNI(hs); complete {
			r.Domain = domain
			return r, true
		}
	}
	return r, false
}

// HTTP/1 请求行认得的方法，后面必须紧跟一个空格。
var httpMethods = [...]string{"GET ", "POST ", "HEAD ", "PUT ", "DELETE ", "OPTIONS ", "CONNECT ", "PATCH ", "TRACE "}

// streamHTTP 认 HTTP/1 请求：开头是已知方法，再在请求头里找 Host。
func streamHTTP(b []byte) (Result, bool) {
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
	first := true
	for {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return r, false // 这一行还没收全
		}
		line := bytes.TrimSuffix(b[:i], []byte{'\r'})
		b = b[i+1:]
		if first { // 请求行
			first = false
			continue
		}
		if len(line) == 0 {
			return r, true // 请求头结束，没有 Host
		}
		name, value, ok := bytes.Cut(line, []byte{':'})
		if ok && bytes.EqualFold(bytes.TrimSpace(name), []byte("host")) {
			r.Domain = normalizeDomain(hostOnly(bytes.TrimSpace(value)))
			return r, true
		}
	}
}

// hostOnly 去掉 Host 里的端口；[v6] 字面量原样返回（随后按非法字符丢弃）。
func hostOnly(h []byte) []byte {
	if len(h) > 0 && h[0] == '[' {
		return h
	}
	if i := bytes.IndexByte(h, ':'); i >= 0 && bytes.Count(h, []byte{':'}) == 1 {
		return h[:i]
	}
	return h
}

// normalizeDomain 把嗅到的名字规整成小写域名（去掉末尾的点）；IP 字面量、超长、含域名以外字符的
// 返回空。只收 ASCII：国际化域名在 SNI 与 Host 里都是 punycode。
func normalizeDomain(s []byte) string {
	s = bytes.TrimSuffix(s, []byte{'.'})
	if len(s) == 0 || len(s) > 253 {
		return ""
	}
	out := make([]byte, len(s))
	for i, c := range s {
		switch {
		case c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '.', c == '_':
		default:
			return ""
		}
		out[i] = c
	}
	d := string(out)
	if _, err := netip.ParseAddr(d); err == nil {
		return ""
	}
	return d
}

// reader 是只进不退的字节读取器：任何一次越界都置 bad，之后的读都返回零值，
// 调用方只在一组读之后查一次 bad。
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) bytes(n int) []byte {
	if r.bad || n < 0 || n > len(r.b) {
		r.bad, r.b = true, nil
		return nil
	}
	v := r.b[:n:n]
	r.b = r.b[n:]
	return v
}

// bytesN 与 bytes 相同，长度是线上读来的 64 位值（QUIC 变长整数）：先按 64 位比再转 int，
// 32 位平台上不会截断成一个看似合法的小数。
func (r *reader) bytesN(n uint64) []byte {
	if n > uint64(len(r.b)) {
		r.bad, r.b = true, nil
		return nil
	}
	return r.bytes(int(n))
}

func (r *reader) u8() int {
	v := r.bytes(1)
	if v == nil {
		return 0
	}
	return int(v[0])
}

func (r *reader) u16() int {
	v := r.bytes(2)
	if v == nil {
		return 0
	}
	return int(v[0])<<8 | int(v[1])
}

// varint 读 QUIC 变长整数（RFC 9000 §16）。
func (r *reader) varint() uint64 {
	first := r.bytes(1)
	if first == nil {
		return 0
	}
	v := uint64(first[0] & 0x3f)
	for _, c := range r.bytes(1<<(first[0]>>6) - 1) {
		v = v<<8 | uint64(c)
	}
	return v
}

// ClientHello 解析（RFC 8446 §4.1.2），TLS 与 QUIC 共用。
const (
	handshakeClientHello = 1
	extServerName        = 0
	serverNameHost       = 0
)

// clientHelloSNI 解析握手消息 hs，取 server_name 扩展里的 host_name。complete 为假表示消息还没收全；
// 收全了但不是 ClientHello、格式不对、没有 SNI 都返回空域名。
func clientHelloSNI(hs []byte) (domain string, complete bool) {
	if len(hs) < 4 {
		return "", false
	}
	if hs[0] != handshakeClientHello {
		return "", true
	}
	n := int(hs[1])<<16 | int(hs[2])<<8 | int(hs[3])
	if n > MaxBytes {
		return "", true
	}
	if len(hs) < 4+n {
		return "", false
	}
	r := reader{b: hs[4 : 4+n]}
	r.bytes(2 + 32)  // legacy_version、random
	r.bytes(r.u8())  // legacy_session_id
	r.bytes(r.u16()) // cipher_suites
	r.bytes(r.u8())  // legacy_compression_methods
	exts := reader{b: r.bytes(r.u16())}
	if r.bad {
		return "", true
	}
	for len(exts.b) > 0 {
		typ := exts.u16()
		data := exts.bytes(exts.u16())
		if exts.bad {
			return "", true
		}
		if typ != extServerName {
			continue
		}
		list := reader{b: data}
		names := reader{b: list.bytes(list.u16())}
		for len(names.b) > 0 {
			kind := names.u8()
			name := names.bytes(names.u16())
			if names.bad {
				break
			}
			if kind == serverNameHost {
				return normalizeDomain(name), true
			}
		}
		return "", true
	}
	return "", true
}
