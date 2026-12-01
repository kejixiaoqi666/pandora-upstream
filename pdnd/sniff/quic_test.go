package sniff

import (
	"encoding/hex"
	"testing"

	quic "github.com/apernet/quic-go"
)

// RFC 9001 附录 A.1 与 RFC 9369 附录 A.1 的客户端 Initial 密钥，DCID 为 8394c8f03e515708。
func TestDeriveInitialRFCVectors(t *testing.T) {
	dcid, _ := hex.DecodeString("8394c8f03e515708")
	for _, c := range []struct {
		version     uint32
		key, iv, hp string
	}{
		{quicV1, "1f369613dd76d5467730efcbe3b1a22d", "fa044b2f42a3fd3b46fb255c", "9f50449e04a0e810283a1e9933adedd2"},
		{quicV2, "8b1a0bc121284290a29e0971b5cd045d", "91f73e2351d8fa91660e909f", "45b95e15235d6f45a6b19cbcb0294ba9"},
	} {
		key, iv, hp := deriveInitial(dcid, c.version)
		if hex.EncodeToString(key) != c.key || hex.EncodeToString(iv) != c.iv || hex.EncodeToString(hp) != c.hp {
			t.Errorf("版本 %#x：key=%x iv=%x hp=%x", c.version, key, iv, hp)
		}
	}
}

func TestQUICSnifferRealClient(t *testing.T) {
	for name, v := range map[string]quic.Version{"v1": quic.Version1, "v2": quic.Version2} {
		t.Run(name, func(t *testing.T) {
			pkts := captureQUICInitials(t, "Video.Example.COM", v)
			want := Result{Protocol: QUIC, Domain: "video.example.com"}
			feed := func(order []int) (Result, bool, int) {
				var s QUICSniffer
				for i, k := range order {
					if r, done := s.Add(pkts[k]); done {
						return r, true, i + 1
					}
				}
				return s.Result(), false, len(order)
			}
			var order []int
			for i := range pkts {
				order = append(order, i)
			}
			r, done, used := feed(order)
			if !done || r != want {
				t.Fatalf("顺序喂 %d 个包：done=%v r=%+v", len(pkts), done, r)
			}
			t.Logf("ClientHello 用了 %d 个包（共收到 %d 个）", used, len(pkts))
			if used > 1 {
				// 跨包：只给首包时应认出 QUIC、等下一个。
				var s QUICSniffer
				if r, done := s.Add(pkts[0]); done || r.Protocol != QUIC {
					t.Fatalf("只给首包：done=%v r=%+v", done, r)
				}
				// 倒序（CRYPTO 乱序到达）、重复到达也要拼得出来。
				var rev []int
				for i := used - 1; i >= 0; i-- {
					rev = append(rev, i, i)
				}
				if r, done, _ := feed(rev); !done || r != want {
					t.Fatalf("倒序加重复：done=%v r=%+v", done, r)
				}
			}
			// 首包改坏一个字节：解不开，第一个包就判定不是 QUIC。
			bad := append([]byte(nil), pkts[0]...)
			bad[len(bad)-1] ^= 0xff
			var b QUICSniffer
			if r, done := b.Add(bad); !done || r != (Result{}) {
				t.Fatalf("坏包：done=%v r=%+v", done, r)
			}
			// 每个截断长度都不能 panic。
			for n := range len(pkts[0]) {
				var s QUICSniffer
				r, _ := s.Add(pkts[0][:n])
				checkResult(t, r)
			}
		})
	}
}

func TestQUICSnifferCrafted(t *testing.T) {
	hs := handshakeOf(t, tlsClientHello(t, "crafted.example.com"))
	dcid := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	want := Result{Protocol: QUIC, Domain: "crafted.example.com"}
	half := len(hs) / 2

	t.Run("一个包里两个乱序的 CRYPTO 帧", func(t *testing.T) {
		payload := append(cryptoFrame(half, hs[half:]), cryptoFrame(0, hs[:half])...)
		var s QUICSniffer
		if r, done := s.Add(sealInitial(t, dcid, quicV1, 0, payload)); !done || r != want {
			t.Fatalf("done=%v r=%+v", done, r)
		}
	})
	t.Run("两个包、带 ACK 与 PING，后面合并着别的长头包", func(t *testing.T) {
		ack := []byte{0x02, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00} // 最大确认 0、延迟 0、1 段区间
		p1 := append(sealInitial(t, dcid, quicV2, 0, append(append([]byte{0x01}, ack...), cryptoFrame(0, hs[:half])...)),
			sealInitial(t, []byte{9, 9, 9, 9}, quicV2, 1, cryptoFrame(0, []byte("junk")))...) // 不同 DCID 的不算
		var s QUICSniffer
		if r, done := s.Add(p1); done || r.Protocol != QUIC {
			t.Fatalf("第一个包：done=%v r=%+v", done, r)
		}
		if r, done := s.Add(sealInitial(t, dcid, quicV2, 2, cryptoFrame(half, hs[half:]))); !done || r != want {
			t.Fatalf("第二个包：done=%v r=%+v", done, r)
		}
		// 结论定了以后再喂什么都不变。
		if r, done := s.Add([]byte{0xff}); !done || r != want {
			t.Fatalf("定了以后：done=%v r=%+v", done, r)
		}
	})
	t.Run("CRYPTO 偏移超出上限的包不收", func(t *testing.T) {
		var s QUICSniffer
		if r, done := s.Add(sealInitial(t, dcid, quicV1, 0, cryptoFrame(quicMaxCrypto, []byte{1}))); !done || r != (Result{}) {
			t.Fatalf("首包就越限：done=%v r=%+v", done, r)
		}
		s = QUICSniffer{}
		s.Add(sealInitial(t, dcid, quicV1, 0, cryptoFrame(0, hs[:half])))
		big := cryptoFrame(quicMaxCrypto-2, []byte{1, 2, 3})
		if r, done := s.Add(sealInitial(t, dcid, quicV1, 1, big)); done || r.Protocol != QUIC {
			t.Fatalf("越限的后续包：done=%v r=%+v", done, r)
		}
	})
	t.Run("Initial 里不该有的帧、越界的帧长", func(t *testing.T) {
		for _, payload := range [][]byte{
			{0x08, 0x00, 0x00},             // STREAM
			{0x06, 0x00, 0x44, 0x00, 1, 2}, // CRYPTO 声明 1024 字节、只有 2 字节
			{0x02, 0x00, 0x00, 0xbf, 0xff}, // ACK 区间数是个大数、后面没了
			{0x06, 0xc0, 0, 0, 0, 0, 0, 0}, // CRYPTO 偏移截断
		} {
			var s QUICSniffer
			if r, done := s.Add(sealInitial(t, dcid, quicV1, 0, payload)); !done || r != (Result{}) {
				t.Errorf("% x：done=%v r=%+v", payload, done, r)
			}
		}
	})
	t.Run("CRYPTO 里不是 ClientHello", func(t *testing.T) {
		var s QUICSniffer
		if r, done := s.Add(sealInitial(t, dcid, quicV1, 0, cryptoFrame(0, []byte{2, 0, 0, 0}))); !done || r != (Result{Protocol: QUIC}) {
			t.Fatalf("done=%v r=%+v", done, r)
		}
	})
}

func TestQUICSnifferNotQUIC(t *testing.T) {
	for name, p := range map[string][]byte{
		"DNS":     {0x12, 0x34, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
		"短头":      {0x40, 1, 2, 3, 4, 5, 6, 7, 8},
		"长头截断":    {0xc0, 0, 0, 0, 1, 8},
		"未知版本":    append([]byte{0xc0, 0xaa, 0xbb, 0xcc, 0xdd, 4, 1, 2, 3, 4, 0, 0, 0x41, 0x00}, make([]byte, 64)...),
		"DCID 超长": append([]byte{0xc0, 0, 0, 0, 1, 21}, make([]byte, 64)...),
		"空包":      {},
	} {
		var s QUICSniffer
		r, done := s.Add(p)
		if !done || r != (Result{}) {
			t.Errorf("%s：done=%v r=%+v", name, done, r)
		}
		if r2, d2 := s.Add(p); !d2 || r2 != r {
			t.Errorf("%s：再喂结论变了", name)
		}
	}
}
