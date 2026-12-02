package sniff

// QUIC Initial 嗅探（批 1d-2）：客户端第一批 Initial 包用公开盐和目标连接 ID 派生的密钥加密
// （RFC 9001 §5.2，v2 见 RFC 9369），任何中间人都能解开，这里只解开取 ClientHello 的 SNI，不回包、不改包。
// ClientHello 可能跨多个 Initial（后量子密钥交换时一个包装不下），CRYPTO 帧还可能乱序（Chrome 会打散），
// 所以按偏移拼接，拼出完整的握手消息再解析。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
)

// QUIC 是 QUIC 连接的应用层协议名（与 TLS、HTTP 同在 app_protocol 取值里）。
const QUIC = "quic"

const (
	quicV1 = 0x00000001
	quicV2 = 0x6b3343cf
	// quicMaxCrypto 是拼 ClientHello 最多收的 CRYPTO 数据量；超过就放弃。
	quicMaxCrypto = 16 << 10
)

var (
	quicSaltV1 = []byte{0x38, 0x76, 0x2c, 0xf7, 0xf5, 0x59, 0x34, 0xb3, 0x4d, 0x17, 0x9a, 0xe6, 0xa4, 0xc8, 0x0c, 0xad, 0xcc, 0xbb, 0x7f, 0x0a}
	quicSaltV2 = []byte{0x0d, 0xed, 0xe3, 0xde, 0xf7, 0x00, 0xa6, 0xdb, 0x81, 0x93, 0x81, 0xbe, 0x6e, 0x26, 0x9d, 0xcb, 0xf9, 0xbd, 0x2e, 0xd9}
)

// QUICSniffer 逐个吃客户端发来的 UDP 包，认出 QUIC 并取 SNI。零值可用，不能并发使用。
type QUICSniffer struct {
	dcid    []byte // 第一个 Initial 的目标连接 ID：同一批 Initial 都用它派生密钥
	version uint32
	keys    *quicKeys
	crypto  []byte // 按偏移拼好的 CRYPTO 数据
	have    []bool // crypto 每个字节是否已收到
	quic    bool   // 至少解开过一个 Initial
	done    bool
	result  Result
}

// Add 吃一个 UDP 包。done 为真后结论不再变；第一个包就不是 QUIC Initial 时立即 done、Protocol 为空。
// p 不会被修改或留用。
func (s *QUICSniffer) Add(p []byte) (Result, bool) {
	if s.done {
		return s.result, true
	}
	ok := false
	for len(p) > 0 {
		rest, decoded, valid := s.packet(p)
		if !valid {
			break
		}
		ok = ok || decoded
		p = rest
	}
	if !ok && !s.quic {
		// 第一个包就解不开：不是 QUIC（或不是客户端的首批 Initial），不再等。
		return s.finish(Result{})
	}
	if s.quic {
		s.result.Protocol = QUIC
	}
	if domain, complete := parseClientHello(s.contiguous()); complete {
		s.result.Domain = domain
		return s.finish(s.result)
	}
	return s.result, false
}

// Result 返回目前的结论（超时时用）：解开过 Initial 就是 QUIC，域名有没有看 ClientHello 收没收全。
func (s *QUICSniffer) Result() Result { return s.result }

func (s *QUICSniffer) finish(r Result) (Result, bool) {
	s.done, s.result = true, r
	s.crypto, s.have, s.keys = nil, nil, nil
	return r, true
}

// contiguous 返回从偏移 0 起连续收到的 CRYPTO 数据。
func (s *QUICSniffer) contiguous() []byte {
	n := 0
	for n < len(s.have) && s.have[n] {
		n++
	}
	return s.crypto[:n]
}

// packet 解析 p 开头的一个长头包：是本批的 Initial 就解密并收下 CRYPTO 帧（decoded 为真）；
// rest 是同一 UDP 包里合并在后面的包。valid 为假表示 p 不是可识别的长头包，停止解析。
func (s *QUICSniffer) packet(p []byte) (rest []byte, decoded, valid bool) {
	if len(p) < 7 || p[0]&0x80 == 0 || p[0]&0x40 == 0 {
		return nil, false, false
	}
	version := binary.BigEndian.Uint32(p[1:5])
	typ := p[0] & 0x30 >> 4
	initial := (version == quicV1 && typ == 0) || (version == quicV2 && typ == 1)
	r := &reader{b: p[5:]}
	dcid := r.take(r.u8())
	r.take(r.u8()) // 源连接 ID
	if r.bad || len(dcid) > 20 {
		return nil, false, false
	}
	if initial {
		r.take(int(quicVarint(r))) // 令牌
	}
	length := int(quicVarint(r))
	if r.bad || length > len(r.b) {
		return nil, false, false
	}
	pnOffset := len(p) - len(r.b)
	rest = p[pnOffset+length:]
	if !initial {
		return rest, false, true
	}
	if s.dcid == nil {
		s.dcid, s.version = append([]byte(nil), dcid...), version
		s.keys = newQUICKeys(dcid, version)
	} else if version != s.version || string(dcid) != string(s.dcid) {
		return rest, false, true
	}
	payload := s.keys.open(p[:pnOffset+length], pnOffset)
	if payload == nil {
		return rest, false, true
	}
	if !s.frames(payload) {
		return rest, false, true
	}
	s.quic = true
	return rest, true, true
}

// frames 收下明文里的 CRYPTO 帧；遇到 Initial 包里不该有的帧返回假。
func (s *QUICSniffer) frames(b []byte) bool {
	r := &reader{b: b}
	for len(r.b) > 0 && !r.bad {
		typ := quicVarint(r)
		switch typ {
		case 0x00, 0x01: // PADDING、PING
		case 0x02, 0x03: // ACK（客户端首批里一般没有，按格式跳过）
			quicVarint(r) // 最大确认号
			quicVarint(r) // 确认延迟
			ranges := quicVarint(r)
			quicVarint(r) // 第一段
			for i := uint64(0); i < ranges && !r.bad; i++ {
				quicVarint(r)
				quicVarint(r)
			}
			if typ == 0x03 { // 带 ECN 计数
				quicVarint(r)
				quicVarint(r)
				quicVarint(r)
			}
		case 0x06: // CRYPTO
			off := quicVarint(r)
			data := r.take(int(quicVarint(r)))
			if r.bad || off+uint64(len(data)) > quicMaxCrypto {
				return false
			}
			end := int(off) + len(data)
			if end > len(s.crypto) {
				s.crypto = append(s.crypto, make([]byte, end-len(s.crypto))...)
				s.have = append(s.have, make([]bool, end-len(s.have))...)
			}
			copy(s.crypto[off:end], data)
			for i := int(off); i < end; i++ {
				s.have[i] = true
			}
		case 0x1c: // CONNECTION_CLOSE
			return true
		default:
			return false
		}
	}
	return !r.bad
}

// quicVarint 读 QUIC 变长整数（RFC 9000 §16）。
func quicVarint(r *reader) uint64 {
	first := r.take(1)
	if first == nil {
		return 0
	}
	n := 1 << (first[0] >> 6)
	v := uint64(first[0] & 0x3f)
	more := r.take(n - 1)
	if more == nil && n > 1 {
		return 0
	}
	for _, c := range more {
		v = v<<8 | uint64(c)
	}
	return v
}

type quicKeys struct {
	aead cipher.AEAD
	iv   []byte
	hp   cipher.Block
}

func newQUICKeys(dcid []byte, version uint32) *quicKeys {
	salt, prefix := quicSaltV1, "quic "
	if version == quicV2 {
		salt, prefix = quicSaltV2, "quicv2 "
	}
	initial, err := hkdf.Extract(sha256.New, dcid, salt)
	if err != nil {
		return nil
	}
	client := expandLabel(initial, "client in", 32)
	key := expandLabel(client, prefix+"key", 16)
	iv := expandLabel(client, prefix+"iv", 12)
	hpKey := expandLabel(client, prefix+"hp", 16)
	block, err1 := aes.NewCipher(key)
	hp, err2 := aes.NewCipher(hpKey)
	if err1 != nil || err2 != nil || iv == nil {
		return nil
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil
	}
	return &quicKeys{aead: aead, iv: iv, hp: hp}
}

// expandLabel 是 TLS 1.3 的 HKDF-Expand-Label（上下文为空）。
func expandLabel(secret []byte, label string, n int) []byte {
	full := "tls13 " + label
	info := make([]byte, 0, 4+len(full))
	info = append(info, byte(n>>8), byte(n), byte(len(full)))
	info = append(info, full...)
	info = append(info, 0)
	out, err := hkdf.Expand(sha256.New, secret, string(info), n)
	if err != nil {
		return nil
	}
	return out
}

// open 去掉包头保护并解密，返回明文帧；解不开返回 nil。pkt 是整个包（到 Length 为止），不改动它。
func (k *quicKeys) open(pkt []byte, pnOffset int) []byte {
	if k == nil || len(pkt) < pnOffset+4+16 {
		return nil
	}
	var mask [16]byte
	k.hp.Encrypt(mask[:], pkt[pnOffset+4:pnOffset+20])
	first := pkt[0] ^ mask[0]&0x0f
	pnLen := int(first&0x03) + 1
	header := make([]byte, pnOffset+pnLen)
	copy(header, pkt)
	header[0] = first
	var pn uint64
	for i := range pnLen {
		header[pnOffset+i] ^= mask[1+i]
		pn = pn<<8 | uint64(header[pnOffset+i])
	}
	nonce := make([]byte, len(k.iv))
	copy(nonce, k.iv)
	for i := range 8 {
		nonce[len(nonce)-1-i] ^= byte(pn >> (8 * i))
	}
	plain, err := k.aead.Open(nil, nonce, pkt[pnOffset+pnLen:], header)
	if err != nil {
		return nil
	}
	return plain
}
