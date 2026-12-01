package sniff

// QUIC Initial 嗅探：客户端首批 Initial 包用公开盐与目标连接 ID 派生的密钥加密（RFC 9001 §5.2，
// v2 见 RFC 9369），任何中间人都解得开。这里只解开取 ClientHello 的 SNI，不回包、不改包。
// ClientHello 可能跨多个 Initial（带后量子密钥交换时一个包装不下），CRYPTO 帧还可能乱序
// （Chrome 会打散），所以按偏移拼接，拼出完整的握手消息再解析。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
)

const (
	quicV1 = 0x00000001
	quicV2 = 0x6b3343cf
	// quicMaxCrypto 是拼 ClientHello 最多收的 CRYPTO 数据量，偏移或长度超出就当这个包不是正常的首批。
	quicMaxCrypto = 16 << 10
	// quicMaxCID 是连接 ID 的长度上限（RFC 9000 §17.2）。
	quicMaxCID = 20
)

var (
	quicSaltV1 = []byte{0x38, 0x76, 0x2c, 0xf7, 0xf5, 0x59, 0x34, 0xb3, 0x4d, 0x17, 0x9a, 0xe6, 0xa4, 0xc8, 0x0c, 0xad, 0xcc, 0xbb, 0x7f, 0x0a}
	quicSaltV2 = []byte{0x0d, 0xed, 0xe3, 0xde, 0xf7, 0x00, 0xa6, 0xdb, 0x81, 0x93, 0x81, 0xbe, 0x6e, 0x26, 0x9d, 0xcb, 0xf9, 0xbd, 0x2e, 0xd9}
)

// QUICSniffer 逐个吃客户端发来的 UDP 包，认出 QUIC 并取 SNI。零值可用，不能并发使用。
type QUICSniffer struct {
	dcid    []byte // 第一个 Initial 的目标连接 ID：同一批 Initial 都用它派生的密钥
	version uint32
	keys    *initialKeys
	crypto  []byte // 按偏移拼好的 CRYPTO 数据
	have    []bool // crypto 每个字节是否已收到
	done    bool
	result  Result
}

// Add 吃一个 UDP 包。done 为真后结论不再变；第一个包就不是可解开的 QUIC Initial 时立即 done、
// Protocol 为空。p 不会被修改或留用。
func (s *QUICSniffer) Add(p []byte) (Result, bool) {
	if s.done {
		return s.result, true
	}
	decoded := false
	for len(p) > 0 {
		rest, ok, valid := s.packet(p)
		if !valid {
			break
		}
		decoded = decoded || ok
		p = rest
	}
	if decoded {
		s.result.Protocol = QUIC
	}
	if s.result.Protocol == "" {
		// 第一个包就解不开：不是 QUIC（或不是客户端的首批 Initial），不再等。
		return s.finish(Result{})
	}
	if domain, complete := clientHelloSNI(s.contiguous()); complete {
		s.result.Domain = domain
		return s.finish(s.result)
	}
	return s.result, false
}

// Result 返回目前的结论（超时时用）：解开过 Initial 就是 QUIC，域名有没有看 ClientHello 收没收全。
func (s *QUICSniffer) Result() Result { return s.result }

func (s *QUICSniffer) finish(r Result) (Result, bool) {
	s.done, s.result = true, r
	s.dcid, s.keys, s.crypto, s.have = nil, nil, nil, nil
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
// rest 是同一 UDP 包里合并在后面的包。valid 为假表示 p 不是认得的长头包，停止解析。
func (s *QUICSniffer) packet(p []byte) (rest []byte, decoded, valid bool) {
	// 长头：最高位 1、固定位 1（RFC 9000 §17.2）。
	if len(p) < 7 || p[0]&0xc0 != 0xc0 {
		return nil, false, false
	}
	version := binary.BigEndian.Uint32(p[1:5])
	if version != quicV1 && version != quicV2 {
		return nil, false, false
	}
	typ := p[0] >> 4 & 0x03
	initial := (version == quicV1 && typ == 0) || (version == quicV2 && typ == 1)
	r := reader{b: p[5:]}
	dcid := r.bytes(r.u8())
	r.bytes(r.u8()) // 源连接 ID
	if r.bad || len(dcid) > quicMaxCID {
		return nil, false, false
	}
	if initial {
		r.bytesN(r.varint()) // 令牌
	}
	length := r.varint()
	if r.bad || length > uint64(len(r.b)) {
		return nil, false, false
	}
	end := len(p) - len(r.b) + int(length)
	pnOffset := len(p) - len(r.b)
	rest = p[end:]
	if !initial {
		return rest, false, true
	}
	if s.keys == nil {
		s.dcid, s.version = append([]byte(nil), dcid...), version
		s.keys = newInitialKeys(dcid, version)
	} else if version != s.version || string(dcid) != string(s.dcid) {
		return rest, false, true
	}
	payload := s.keys.open(p[:end], pnOffset)
	if payload == nil || !s.frames(payload) {
		return rest, false, true
	}
	return rest, true, true
}

// frames 收下 Initial 明文里的 CRYPTO 帧；遇到 Initial 包里不该有的帧、或 CRYPTO 超出上限返回假。
func (s *QUICSniffer) frames(b []byte) bool {
	r := reader{b: b}
	for len(r.b) > 0 {
		switch typ := r.varint(); typ {
		case 0x00, 0x01: // PADDING、PING
		case 0x02, 0x03: // ACK（客户端首批里一般没有，按格式跳过）
			r.varint() // 最大确认号
			r.varint() // 确认延迟
			ranges := r.varint()
			r.varint() // 第一段
			for i := uint64(0); i < ranges && !r.bad; i++ {
				r.varint()
				r.varint()
			}
			if typ == 0x03 { // 带 ECN 计数
				r.varint()
				r.varint()
				r.varint()
			}
		case 0x06: // CRYPTO
			off := r.varint()
			data := r.bytesN(r.varint())
			if r.bad || off > quicMaxCrypto || uint64(len(data)) > quicMaxCrypto-off {
				return false
			}
			s.place(int(off), data)
		case 0x1c: // CONNECTION_CLOSE：后面不再有帧要看
			return true
		default:
			return false
		}
		if r.bad {
			return false
		}
	}
	return true
}

// place 把一段 CRYPTO 数据放到偏移 off 处（调用方已核对 off+len(data) ≤ quicMaxCrypto）。
func (s *QUICSniffer) place(off int, data []byte) {
	end := off + len(data)
	if end > len(s.crypto) {
		s.crypto = append(s.crypto, make([]byte, end-len(s.crypto))...)
		s.have = append(s.have, make([]bool, end-len(s.have))...)
	}
	copy(s.crypto[off:end], data)
	for i := off; i < end; i++ {
		s.have[i] = true
	}
}

// initialKeys 是客户端方向的 Initial 密钥（RFC 9001 §5.2）。
type initialKeys struct {
	aead cipher.AEAD
	iv   []byte
	hp   cipher.Block
}

func newInitialKeys(dcid []byte, version uint32) *initialKeys {
	key, iv, hpKey := deriveInitial(dcid, version)
	if key == nil {
		return nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil
	}
	hp, err := aes.NewCipher(hpKey)
	if err != nil {
		return nil
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil
	}
	return &initialKeys{aead: aead, iv: iv, hp: hp}
}

// deriveInitial 派生客户端方向 Initial 包的 AEAD 密钥、IV 与包头保护密钥；失败时全为 nil。
func deriveInitial(dcid []byte, version uint32) (key, iv, hp []byte) {
	salt, prefix := quicSaltV1, "quic "
	if version == quicV2 {
		salt, prefix = quicSaltV2, "quicv2 "
	}
	initial, err := hkdf.Extract(sha256.New, dcid, salt)
	if err != nil {
		return nil, nil, nil
	}
	client := expandLabel(initial, "client in", 32)
	key = expandLabel(client, prefix+"key", 16)
	iv = expandLabel(client, prefix+"iv", 12)
	hp = expandLabel(client, prefix+"hp", 16)
	if key == nil || iv == nil || hp == nil {
		return nil, nil, nil
	}
	return key, iv, hp
}

// expandLabel 是 TLS 1.3 的 HKDF-Expand-Label（RFC 8446 §7.1），上下文为空。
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

// open 去掉包头保护并解密（RFC 9001 §5.3、§5.4），返回明文帧；解不开返回 nil。
// pkt 是整个包（到 Length 为止），不改动它。
func (k *initialKeys) open(pkt []byte, pnOffset int) []byte {
	// 包头保护的采样从包号字段起第 4 字节开始取 16 字节。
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
