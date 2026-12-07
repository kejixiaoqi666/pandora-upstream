// Package sniff 从客户端最先发来的字节里认出应用层协议和目标域名，供分流规则的
// app_protocol 条件、以及目标只有 IP 时的域名条件使用（按需嗅探，见 kernel/sniff_conn.go、
// kernel/sniff_packet.go）。
//
// 只看连接开头：TCP 认 TLS ClientHello 的 SNI、HTTP/1 请求的 Host、BitTorrent 握手（StreamSniffer）；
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

// Transport 返回能嗅出应用层协议 name 的传输层：TLS、HTTP、BitTorrent 从 TCP 流认（StreamSniffer），
// QUIC 从 UDP 包认（QUICSniffer）；不认得的返回空串。
func Transport(name string) string {
	switch name {
	case TLS, HTTP, BitTorrent:
		return "tcp"
	case QUIC:
		return "udp"
	}
	return ""
}

// MaxBytes 是 TCP 嗅探最多解析的字节数：一条最大的 TLS 明文记录（16 KiB 加 5 字节头）再留些余量。
// 攒到这么多还认不全就放弃，按已知信息选出站（StreamSniffer 截断）。
const MaxBytes = 18 << 10

// Result 是一次嗅探的结论。Protocol 为空表示没认出；Domain 为空表示没拿到域名
// （没有 SNI、Host 是 IP 字面量或不合法）。
type Result struct {
	Protocol string
	Domain   string
}

// StreamSniffer 逐段吃 TCP 客户端最先发来的字节，认 TLS ClientHello 的 SNI、HTTP/1 的 Host、BitTorrent 握手。
// 解析状态跨 Add 保留，每个字节只看常数次：客户端每次只发一个字节（慢滴）也是线性的，一条连接不能按平方吃 CPU。
// 只看前 MaxBytes 字节：攒到这么多即下结论，之后的字节不参与（结论与客户端怎么分块无关）。零值可用，不能并发使用。
type StreamSniffer struct {
	buf    []byte // 已收的前 MaxBytes 字节（自己的副本）
	done   bool
	result Result
	pos    int    // TLS：下一条记录头的位置；HTTP：当前行的开头
	scan   int    // HTTP：当前行里已经找过换行的位置
	hs     []byte // TLS：已收全的记录正文拼起来的握手消息
	method bool   // HTTP：请求方法已认出
	line   bool   // HTTP：请求行已过
}

// Add 吃 p（接在之前给的字节后面）。done 为假表示还要更多数据才能下结论，调用方接着喂，超时就按 Result 办。
// done 为真之后结论不再变。p 不会被修改或留用。
func (s *StreamSniffer) Add(p []byte) (Result, bool) {
	if s.done {
		return s.result, true
	}
	s.buf = append(s.buf, p[:min(len(p), MaxBytes-len(s.buf))]...)
	r, done := s.parse()
	if done || len(s.buf) >= MaxBytes {
		s.done, s.buf, s.hs = true, nil, nil
	}
	s.result = r
	return r, s.done
}

// Result 返回目前的结论（超时、客户端半关时用）。
func (s *StreamSniffer) Result() Result { return s.result }

func (s *StreamSniffer) parse() (Result, bool) {
	if len(s.buf) == 0 {
		return Result{}, false
	}
	switch s.buf[0] {
	case recordHandshake:
		return s.tls()
	case btHeader[0]:
		return streamBitTorrent(s.buf)
	default:
		return s.http()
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

// tls 认 TLS 记录里的 ClientHello。握手消息可能跨多条记录，按记录把正文拼起来；ClientHello 收全即下结论，
// 不看后面的字节（客户端可能紧跟着发 0-RTT 早期数据）。收全之前只看握手头 4 字节判断收没收全（helloComplete），
// 不每次重拼、重解。
func (s *StreamSniffer) tls() (Result, bool) {
	b := s.buf
	if len(b) < 2 {
		return Result{}, false
	}
	// 记录版本的高字节总是 3（SSL 3.0 / TLS 1.x）。
	if b[1] != 3 {
		return Result{}, true
	}
	r := Result{Protocol: TLS}
	for {
		rec := b[s.pos:]
		if len(rec) < recordHeaderLen {
			return r, false
		}
		if rec[0] != recordHandshake || rec[1] != 3 {
			// 握手还没拼完就来了别的记录，不是正常的 ClientHello。
			return r, true
		}
		n := int(rec[3])<<8 | int(rec[4])
		if n == 0 || n > maxRecordLen {
			return r, true
		}
		body := rec[recordHeaderLen:min(len(rec), recordHeaderLen+n)]
		if helloComplete(s.hs, body) {
			// 限住容量，append 只会复制，不会写进 s.hs 后面
			r.Domain, _ = clientHelloSNI(append(s.hs[:len(s.hs):len(s.hs)], body...))
			return r, true
		}
		if len(body) < n {
			return r, false // 这条记录还没收全
		}
		s.hs = append(s.hs, body...)
		s.pos += recordHeaderLen + n
	}
}

// helloComplete 报告握手消息 hs 接上 body 之后，clientHelloSNI 能不能下结论（与它开头的判断同口径）。只看头 4 字节，不拼接。
func helloComplete(hs, body []byte) bool {
	have := len(hs) + len(body)
	if have < 4 {
		return false
	}
	at := func(i int) int {
		if i < len(hs) {
			return int(hs[i])
		}
		return int(body[i-len(hs)])
	}
	if at(0) != handshakeClientHello {
		return true
	}
	n := at(1)<<16 | at(2)<<8 | at(3)
	return n > MaxBytes || have >= 4+n
}

// HTTP/1 请求行认得的方法，后面必须紧跟一个空格。
var httpMethods = [...]string{"GET ", "POST ", "HEAD ", "PUT ", "DELETE ", "OPTIONS ", "CONNECT ", "PATCH ", "TRACE "}

// http 认 HTTP/1 请求：开头是已知方法，再在请求头里找 Host。已经看过的行不再看（pos、scan）。
func (s *StreamSniffer) http() (Result, bool) {
	b := s.buf
	if !s.method {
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
		s.method = true
	}
	r := Result{Protocol: HTTP}
	for {
		i := bytes.IndexByte(b[s.scan:], '\n')
		if i < 0 {
			s.scan = len(b)
			return r, false // 这一行还没收全
		}
		end := s.scan + i
		line := bytes.TrimSuffix(b[s.pos:end], []byte{'\r'})
		s.pos, s.scan = end+1, end+1
		if !s.line { // 请求行
			s.line = true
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
	if len(s) == 0 || len(s) > 253 || s[0] == '.' || s[len(s)-1] == '.' {
		return ""
	}
	out := make([]byte, len(s))
	prevDot := false
	for i, c := range s {
		switch {
		case c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
			prevDot = false
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
			prevDot = false
		case c == '.':
			if prevDot {
				return ""
			}
			prevDot = true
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
