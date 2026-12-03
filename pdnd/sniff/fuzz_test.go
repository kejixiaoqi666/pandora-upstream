package sniff

import (
	"encoding/binary"
	"testing"

	quic "github.com/apernet/quic-go"
)

// FuzzStream：任意字节、任意切分点都不能 panic；结论形状合法；前缀下了结论，全部字节的结论与它相同。
func FuzzStream(f *testing.F) {
	hello := tlsClientHello(f, "fuzz.example.com")
	hs := hello[recordHeaderLen:]
	for _, seed := range [][]byte{
		hello,
		append(append([]byte(nil), hello...), 0x17, 3, 3, 0, 1, 0),
		records(hs, 7, 100),
		[]byte("GET / HTTP/1.1\r\nHost: Fuzz.Example.com:80\r\n\r\n"),
		[]byte("CONNECT [2001:db8::1]:443 HTTP/1.1\r\nHost: [2001:db8::1]:443\r\n\r\n"),
		[]byte("\x13BitTorrent protocol\x00"),
		{0x16, 3, 1, 0xff, 0xff, 1, 0xff, 0xff, 0xff},
	} {
		f.Add(seed, uint16(len(seed)/2))
	}
	f.Fuzz(func(t *testing.T, data []byte, cut uint16) {
		full, fullDone := Stream(data)
		checkResult(t, full)
		if len(data) == 0 {
			return
		}
		k := int(cut) % (len(data) + 1)
		r, done := Stream(data[:k])
		checkResult(t, r)
		if done && (!fullDone || r != full) {
			t.Fatalf("前 %d 字节的结论 %+v 与全部字节的 %+v（done=%v）不同", k, r, full, fullDone)
		}
		// 分两段喂同一个 StreamSniffer（增量解析）与一次喂完结论相同
		var s StreamSniffer
		s.Add(data[:k])
		if r2, done2 := s.Add(data[k:]); r2 != full || done2 != fullDone {
			t.Fatalf("在 %d 处切成两段喂：%+v done=%v，一次喂完：%+v done=%v", k, r2, done2, full, fullDone)
		}
	})
}

// FuzzQUICPackets：任意字节按两字节长度前缀切成若干个 UDP 包逐个喂。种子是真客户端的首批 Initial，
// 变异主要落在包头与长度字段上（改了密文就解不开）。
func FuzzQUICPackets(f *testing.F) {
	for _, pkts := range [][][]byte{
		captureQUICInitials(f, "a.example.com", quic.Version1),
		{{0xc0, 0, 0, 0, 1, 8, 1, 2, 3, 4, 5, 6, 7, 8, 0, 0, 0x40, 0x20}},
	} {
		f.Add(joinPackets(pkts))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var s QUICSniffer
		var last Result
		settled := false
		for p := range splitPackets(data) {
			r, done := s.Add(p)
			checkResult(t, r)
			if settled && r != last {
				t.Fatalf("定了 %+v 之后又变成 %+v", last, r)
			}
			last, settled = r, settled || done
		}
	})
}

// FuzzQUICPlaintext：把任意明文封成合法的 Initial（两个包），让变异落在解密之后的帧解析、
// CRYPTO 拼接与 ClientHello 解析上。
func FuzzQUICPlaintext(f *testing.F) {
	hs := handshakeOf(f, tlsClientHello(f, "plain.example.com"))
	half := len(hs) / 2
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8}, cryptoFrame(half, hs[half:]), cryptoFrame(0, hs[:half]), false)
	f.Add([]byte{8}, append([]byte{0x02, 0, 0, 1, 0, 0x01}, cryptoFrame(0, hs)...), []byte{0x1c}, true)
	f.Add([]byte{}, []byte{0x06, 0x7f, 0xff, 0x40, 0x10}, []byte{0x03, 0, 0, 0x80, 0, 0, 2, 0}, false)
	f.Fuzz(func(t *testing.T, dcid, first, second []byte, v2 bool) {
		if len(dcid) > quicMaxCID {
			dcid = dcid[:quicMaxCID]
		}
		version := uint32(quicV1)
		if v2 {
			version = quicV2
		}
		var s QUICSniffer
		r1, done1 := s.Add(sealInitial(t, dcid, version, 0, first))
		checkResult(t, r1)
		r2, done2 := s.Add(sealInitial(t, dcid, version, 1, second))
		checkResult(t, r2)
		if done1 && (r2 != r1 || !done2) {
			t.Fatalf("定了 %+v 之后又变成 %+v（done=%v）", r1, r2, done2)
		}
	})
}

func joinPackets(pkts [][]byte) []byte {
	var out []byte
	for _, p := range pkts {
		out = binary.BigEndian.AppendUint16(out, uint16(len(p)))
		out = append(out, p...)
	}
	return out
}

func splitPackets(data []byte) func(func([]byte) bool) {
	return func(yield func([]byte) bool) {
		for len(data) >= 2 {
			n := min(int(binary.BigEndian.Uint16(data)), len(data)-2)
			if !yield(data[2 : 2+n]) {
				return
			}
			data = data[2+n:]
		}
	}
}
