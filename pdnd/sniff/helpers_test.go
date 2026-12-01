package sniff

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/tls"
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"time"

	quic "github.com/apernet/quic-go"
)

// Stream 把 b 一次喂给新的 StreamSniffer（测试里按「从开头算起的全部字节」下结论用）。
func Stream(b []byte) (Result, bool) {
	var s StreamSniffer
	return s.Add(b)
}

// tlsClientHello 用标准库 TLS 客户端生成一份真实的 ClientHello，返回记录层原样字节。
func tlsClientHello(t testing.TB, serverName string) []byte {
	t.Helper()
	c, s := net.Pipe()
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 64<<10)
		n, _ := s.Read(buf)
		_ = s.Close()
		got <- buf[:n]
	}()
	_ = tls.Client(c, &tls.Config{ServerName: serverName, InsecureSkipVerify: true}).Handshake()
	_ = c.Close()
	b := <-got
	if len(b) < recordHeaderLen+4 || b[0] != recordHandshake {
		t.Fatalf("没拿到 ClientHello：% x", b)
	}
	return b
}

// handshakeOf 取出单条记录里的握手消息。
func handshakeOf(t testing.TB, record []byte) []byte {
	t.Helper()
	n := int(binary.BigEndian.Uint16(record[3:5]))
	if len(record) != recordHeaderLen+n {
		t.Fatalf("ClientHello 不是恰好一条记录：%d 字节、记录长 %d", len(record), n)
	}
	return record[recordHeaderLen:]
}

// records 把握手消息按 sizes 切成若干条 TLS 记录（最后一段吃掉剩余）。
func records(hs []byte, sizes ...int) []byte {
	var out []byte
	for i := 0; len(hs) > 0; i++ {
		n := len(hs)
		if i < len(sizes) && sizes[i] < n {
			n = sizes[i]
		}
		out = append(out, recordHandshake, 3, 1, byte(n>>8), byte(n))
		out = append(out, hs[:n]...)
		hs = hs[n:]
	}
	return out
}

func appendVarint(b []byte, v uint64) []byte {
	switch {
	case v < 1<<6:
		return append(b, byte(v))
	case v < 1<<14:
		return append(b, byte(v>>8)|0x40, byte(v))
	case v < 1<<30:
		return append(b, byte(v>>24)|0x80, byte(v>>16), byte(v>>8), byte(v))
	default:
		return append(b, byte(v>>56)|0xc0, byte(v>>48), byte(v>>40), byte(v>>32), byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
	}
}

// cryptoFrame 是一个 CRYPTO 帧（RFC 9000 §19.6）。
func cryptoFrame(off int, data []byte) []byte {
	b := appendVarint([]byte{0x06}, uint64(off))
	b = appendVarint(b, uint64(len(data)))
	return append(b, data...)
}

// sealInitial 按 RFC 9001 §5 把明文帧封成一个客户端 Initial 包：两字节 Length、两字节包号、
// AEAD 加密后加包头保护。明文不足采样长度时补 PADDING。
func sealInitial(t testing.TB, dcid []byte, version uint32, pn uint16, payload []byte) []byte {
	t.Helper()
	key, iv, hpKey := deriveInitial(dcid, version)
	if key == nil {
		t.Fatal("派生 Initial 密钥失败")
	}
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	hp, _ := aes.NewCipher(hpKey)
	const pnLen = 2
	if len(payload) < 4 {
		payload = append(append([]byte(nil), payload...), make([]byte, 4-len(payload))...)
	}
	typ := byte(0) // v1 的 Initial
	if version == quicV2 {
		typ = 1
	}
	h := []byte{0xc0 | typ<<4 | (pnLen - 1)}
	h = binary.BigEndian.AppendUint32(h, version)
	h = append(h, byte(len(dcid)))
	h = append(h, dcid...)
	h = append(h, 0, 0) // 源连接 ID 为空、令牌为空
	length := pnLen + len(payload) + aead.Overhead()
	h = append(h, byte(length>>8)|0x40, byte(length))
	pnOffset := len(h)
	h = binary.BigEndian.AppendUint16(h, pn)
	nonce := append([]byte(nil), iv...)
	nonce[len(nonce)-2] ^= byte(pn >> 8)
	nonce[len(nonce)-1] ^= byte(pn)
	pkt := aead.Seal(append([]byte(nil), h...), nonce, payload, h)
	var mask [16]byte
	hp.Encrypt(mask[:], pkt[pnOffset+4:pnOffset+20])
	pkt[0] ^= mask[0] & 0x0f
	for i := range pnLen {
		pkt[pnOffset+i] ^= mask[1+i]
	}
	return pkt
}

// captureQUICInitials 用真 QUIC 客户端（apernet/quic-go）向一个只收不回的 UDP 口拨号，收下客户端发出的头几个包。
func captureQUICInitials(t testing.TB, serverName string, version quic.Version) [][]byte {
	t.Helper()
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	dialed := make(chan struct{})
	go func() {
		defer close(dialed)
		_, _ = quic.DialAddr(ctx, ln.LocalAddr().String(),
			&tls.Config{ServerName: serverName, NextProtos: []string{"h3"}, InsecureSkipVerify: true},
			&quic.Config{Versions: []quic.Version{version}})
	}()
	defer func() { cancel(); <-dialed }()
	var pkts [][]byte
	buf := make([]byte, 2048)
	_ = ln.SetReadDeadline(time.Now().Add(2 * time.Second))
	for len(pkts) < 4 {
		n, _, err := ln.ReadFrom(buf)
		if err != nil {
			break
		}
		pkts = append(pkts, append([]byte(nil), buf[:n]...))
		// 首批之后客户端要等重传计时器，收到一批就够。
		_ = ln.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	}
	if len(pkts) == 0 {
		t.Fatal("没收到 QUIC 包")
	}
	return pkts
}

// checkResult 是所有嗅探结果都要满足的形状：协议名认得，域名是规整过的小写域名。
func checkResult(t testing.TB, r Result) {
	t.Helper()
	if r.Protocol != "" && !Known(r.Protocol) {
		t.Fatalf("协议名 %q 不认得", r.Protocol)
	}
	if r.Domain == "" {
		return
	}
	if r.Protocol == "" || r.Protocol == BitTorrent {
		t.Fatalf("%q 不该带域名 %q", r.Protocol, r.Domain)
	}
	if got := normalizeDomain([]byte(r.Domain)); got != r.Domain || strings.ToLower(r.Domain) != r.Domain {
		t.Fatalf("域名 %q 没规整（规整后 %q）", r.Domain, got)
	}
}
