// Package tlsfp 从 TLS ClientHello 的原始字节里算 JA4 风格的指纹（DEF-601，docs/node-defense/DESIGN.md）。
//
// 只做解析与哈希，没有 I/O、没有全局状态，输入来自网络上不可信的对端：所有长度都按剩余字节检查，不分配与声明长度相关的内存，
// 任何不合规的输入返回错误而不是 panic。指纹本身不是身份——同一个 TLS 库的所有客户端指纹相同；它只能当作信号，
// 不能单独用来处置连接（节点侧只在命中已知扫描工具的指纹时发一条弱信号）。
//
// JA4 的定义（FoxIO，TCP 上的 TLS）：
//
//	a = "t" + TLS 版本两位 + SNI 标志（d 有 / i 无）+ 密码套件数两位 + 扩展数两位 + ALPN 首尾字符两位
//	b = SHA-256(排序后的密码套件，4 位小写十六进制，逗号分隔) 的前 12 位十六进制
//	c = SHA-256(排序后的扩展类型（不含 SNI 与 ALPN），逗号分隔 + "_" + 按原顺序的签名算法) 的前 12 位十六进制
//
// GREASE 值（RFC 8701）一律忽略；套件与扩展先排序再哈希，所以 Chrome 每次连接打乱扩展顺序不影响结果。
package tlsfp

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// 解析错误。调用方只需要知道「不是一个完整的 ClientHello」。
var (
	ErrNotHandshake = errors.New("tlsfp: 不是 TLS 握手记录")
	ErrShort        = errors.New("tlsfp: 数据不完整")
	ErrNotHello     = errors.New("tlsfp: 不是 ClientHello")
	ErrMalformed    = errors.New("tlsfp: ClientHello 格式不对")
	ErrFragmented   = errors.New("tlsfp: ClientHello 跨了多条记录")
)

const (
	extServerName          = 0x0000
	extALPN                = 0x0010
	extSignatureAlgorithms = 0x000d
	extSupportedVersions   = 0x002b

	recordHeaderLen    = 5
	handshakeHeaderLen = 4
	// maxRecord 是 TLS 记录体的上限（RFC 8446 明文记录 2^14 字节）。
	maxRecord = 1 << 14
)

// Hello 是 JA4 需要的 ClientHello 字段。
type Hello struct {
	// LegacyVersion 是 ClientHello 头里的版本（FromClientHelloInfo 拿不到，留 0）；Version 是算上 supported_versions 之后的有效最高版本。
	LegacyVersion uint16
	Version       uint16
	// HasSNI 表示带了 server_name 扩展（不管内容）；不保存域名。
	HasSNI     bool
	Ciphers    []uint16 // 原始顺序，含 GREASE
	Extensions []uint16 // 原始顺序，含 GREASE、SNI、ALPN
	SigAlgs    []uint16 // 原始顺序
	// ALPN 是第一个 ALPN 协议名的原始字节；没有为 nil。
	ALPN []byte
}

// ParseHandshake 解析一条不带记录头的握手消息（类型 1 字节 + 长度 3 字节 + ClientHello 体）。
func ParseHandshake(b []byte) (*Hello, error) { return parseHandshake(b, false) }

func parseHandshake(b []byte, inRecord bool) (*Hello, error) {
	if len(b) < handshakeHeaderLen {
		return nil, ErrShort
	}
	if b[0] != 1 {
		return nil, ErrNotHello
	}
	n := int(b[1])<<16 | int(b[2])<<8 | int(b[3])
	if len(b) < handshakeHeaderLen+n {
		if inRecord {
			return nil, ErrFragmented
		}
		return nil, ErrShort
	}
	body := b[handshakeHeaderLen : handshakeHeaderLen+n]
	h := &Hello{}
	r := reader{b: body}
	var ok bool
	if h.LegacyVersion, ok = r.u16(); !ok {
		return nil, ErrMalformed
	}
	if !r.skip(32) { // random
		return nil, ErrMalformed
	}
	sid, ok := r.vec8()
	if !ok || len(sid) > 32 {
		return nil, ErrMalformed
	}
	suites, ok := r.vec16()
	if !ok || len(suites)%2 != 0 || len(suites) == 0 {
		return nil, ErrMalformed
	}
	for i := 0; i+1 < len(suites); i += 2 {
		h.Ciphers = append(h.Ciphers, uint16(suites[i])<<8|uint16(suites[i+1]))
	}
	if comp, ok := r.vec8(); !ok || len(comp) == 0 {
		return nil, ErrMalformed
	}
	h.Version = h.LegacyVersion
	if r.empty() { // 没有扩展：TLS 1.2 以前的写法
		return h, nil
	}
	exts, ok := r.vec16()
	if !ok || !r.empty() {
		return nil, ErrMalformed
	}
	er := reader{b: exts}
	var highest uint16
	for !er.empty() {
		typ, ok1 := er.u16()
		data, ok2 := er.vec16()
		if !ok1 || !ok2 {
			return nil, ErrMalformed
		}
		h.Extensions = append(h.Extensions, typ)
		switch typ {
		case extServerName:
			h.HasSNI = true
		case extALPN:
			if h.ALPN == nil {
				h.ALPN = firstALPN(data)
			}
		case extSignatureAlgorithms:
			if h.SigAlgs == nil {
				h.SigAlgs = u16List(data)
			}
		case extSupportedVersions:
			highest = highestVersion(data, highest)
		}
	}
	if highest != 0 {
		h.Version = highest
	}
	return h, nil
}

type reader struct{ b []byte }

func (r *reader) empty() bool { return len(r.b) == 0 }

func (r *reader) skip(n int) bool {
	if len(r.b) < n {
		return false
	}
	r.b = r.b[n:]
	return true
}

func (r *reader) u16() (uint16, bool) {
	if len(r.b) < 2 {
		return 0, false
	}
	v := uint16(r.b[0])<<8 | uint16(r.b[1])
	r.b = r.b[2:]
	return v, true
}

func (r *reader) vec8() ([]byte, bool) {
	if len(r.b) < 1 {
		return nil, false
	}
	n := int(r.b[0])
	if len(r.b) < 1+n {
		return nil, false
	}
	v := r.b[1 : 1+n]
	r.b = r.b[1+n:]
	return v, true
}

func (r *reader) vec16() ([]byte, bool) {
	if len(r.b) < 2 {
		return nil, false
	}
	n := int(r.b[0])<<8 | int(r.b[1])
	if len(r.b) < 2+n {
		return nil, false
	}
	v := r.b[2 : 2+n]
	r.b = r.b[2+n:]
	return v, true
}

// firstALPN 取 ALPN 扩展里第一个协议名；扩展体格式不对（长度对不上、第一项为空）返回 nil，当作没有 ALPN。
func firstALPN(data []byte) []byte {
	r := reader{b: data}
	list, ok := r.vec16()
	if !ok || !r.empty() {
		return nil
	}
	lr := reader{b: list}
	name, ok := lr.vec8()
	if !ok || len(name) == 0 {
		return nil
	}
	return append([]byte(nil), name...)
}

func u16List(data []byte) []uint16 {
	r := reader{b: data}
	list, ok := r.vec16()
	if !ok || len(list)%2 != 0 {
		return nil
	}
	out := make([]uint16, 0, len(list)/2)
	for i := 0; i+1 < len(list); i += 2 {
		out = append(out, uint16(list[i])<<8|uint16(list[i+1]))
	}
	return out
}

// highestVersion 取 supported_versions（ClientHello 形式：1 字节长度 + 若干 2 字节版本）里最大的非 GREASE 版本。
func highestVersion(data []byte, cur uint16) uint16 {
	r := reader{b: data}
	list, ok := r.vec8()
	if !ok || !r.empty() || len(list)%2 != 0 {
		return cur
	}
	for i := 0; i+1 < len(list); i += 2 {
		v := uint16(list[i])<<8 | uint16(list[i+1])
		if !IsGREASE(v) && v > cur {
			cur = v
		}
	}
	return cur
}

// IsGREASE 判断 RFC 8701 的 GREASE 值：两个字节相同且低 4 位都是 0xa（0x0a0a、0x1a1a … 0xfafa）。
func IsGREASE(v uint16) bool {
	return v&0x0f0f == 0x0a0a && v>>8 == v&0xff
}

func versionString(v uint16) string {
	switch v {
	case 0x0304:
		return "13"
	case 0x0303:
		return "12"
	case 0x0302:
		return "11"
	case 0x0301:
		return "10"
	case 0x0300:
		return "s3"
	case 0x0002:
		return "s2"
	case 0xfeff:
		return "d1"
	case 0xfefd:
		return "d2"
	case 0xfefc:
		return "d3"
	}
	return "00"
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// alpnCode 是 JA4_a 里 ALPN 的两个字符：第一个协议名的首尾字符；没有 ALPN 是 "00"；首或尾不是字母数字时改用整个名字十六进制的首尾字符。
func alpnCode(alpn []byte) string {
	if len(alpn) == 0 {
		return "00"
	}
	first, last := alpn[0], alpn[len(alpn)-1]
	if isAlnum(first) && isAlnum(last) {
		return string([]byte{first, last})
	}
	x := hex.EncodeToString(alpn)
	return string([]byte{x[0], x[len(x)-1]})
}

func count2(n int) string {
	if n > 99 {
		n = 99
	}
	return fmt.Sprintf("%02d", n)
}

func hash12(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

func hexList(vs []uint16, filter func(uint16) bool) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		if filter(v) {
			out = append(out, fmt.Sprintf("%04x", v))
		}
	}
	return out
}

func notGREASE(v uint16) bool { return !IsGREASE(v) }

// JA4 返回完整的 JA4 指纹，形如 t13d1516h2_8daaf6152771_02713d6af862。
func (h *Hello) JA4() string {
	a, b, c := h.Parts()
	return a + "_" + b + "_" + c
}

// Parts 返回 JA4 的三段。
func (h *Hello) Parts() (a, b, c string) {
	sni := "i"
	if h.HasSNI {
		sni = "d"
	}
	ciphers := hexList(h.Ciphers, notGREASE)
	exts := hexList(h.Extensions, notGREASE)
	a = "t" + versionString(h.Version) + sni + count2(len(ciphers)) + count2(len(exts)) + alpnCode(h.ALPN)

	b = "000000000000"
	if len(ciphers) > 0 {
		sort.Strings(ciphers)
		b = hash12(strings.Join(ciphers, ","))
	}

	c = "000000000000"
	hashed := hexList(h.Extensions, func(v uint16) bool { return !IsGREASE(v) && v != extServerName && v != extALPN })
	if len(hashed) > 0 {
		sort.Strings(hashed)
		in := strings.Join(hashed, ",")
		if len(h.SigAlgs) > 0 {
			in += "_" + strings.Join(hexList(h.SigAlgs, func(uint16) bool { return true }), ",")
		}
		c = hash12(in)
	}
	return a, b, c
}
