package sniff

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"

	quic "github.com/apernet/quic-go"
)

// captureQUICInitials 用真 QUIC 客户端向一个只收不回的 UDP 口拨号，收下客户端发出的头几个包。
func captureQUICInitials(t *testing.T, serverName string, version quic.Version) [][]byte {
	t.Helper()
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	go func() {
		_, _ = quic.DialAddr(ctx, ln.LocalAddr().String(), &tls.Config{ServerName: serverName, NextProtos: []string{"h3"}, InsecureSkipVerify: true},
			&quic.Config{Versions: []quic.Version{version}})
	}()
	var pkts [][]byte
	buf := make([]byte, 2048)
	_ = ln.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for len(pkts) < 6 {
		n, _, err := ln.ReadFrom(buf)
		if err != nil {
			break
		}
		pkts = append(pkts, append([]byte(nil), buf[:n]...))
	}
	if len(pkts) == 0 {
		t.Fatal("没收到 QUIC 包")
	}
	return pkts
}

func TestQUICSnifferRealClient(t *testing.T) {
	for name, v := range map[string]quic.Version{"v1": quic.Version1, "v2": quic.Version2} {
		t.Run(name, func(t *testing.T) {
			pkts := captureQUICInitials(t, "Video.Example.COM", v)
			// Go 默认带后量子密钥交换，ClientHello 一个 Initial 装不下：只给首包时应等下一个
			if _, d := new(QUICSniffer).Add(pkts[0]); d {
				t.Fatalf("首包就认全了，没测到跨包拼接（共 %d 个包）", len(pkts))
			}
			var s QUICSniffer
			var r Result
			done := false
			for _, p := range pkts {
				if r, done = s.Add(p); done {
					break
				}
			}
			if !done || r.Protocol != QUIC || r.Domain != "video.example.com" {
				t.Fatalf("包数 %d：done=%v r=%+v", len(pkts), done, r)
			}

			// 倒序喂（CRYPTO 乱序到达）也要拼得出来
			if len(pkts) > 1 {
				var rev QUICSniffer
				done = false
				for i := len(pkts) - 1; i >= 0 && !done; i-- {
					r, done = rev.Add(pkts[i])
				}
				if !done || r.Domain != "video.example.com" {
					t.Fatalf("倒序：done=%v r=%+v", done, r)
				}
			}

			// 改坏一个字节：解不开，第一个包就判定不是 QUIC
			bad := append([]byte(nil), pkts[0]...)
			bad[len(bad)-1] ^= 0xff
			var b QUICSniffer
			if r, done := b.Add(bad); !done || r.Protocol != "" {
				t.Fatalf("坏包：done=%v r=%+v", done, r)
			}
		})
	}
}

func TestQUICSnifferNotQUIC(t *testing.T) {
	for name, p := range map[string][]byte{
		"DNS":  {0x12, 0x34, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
		"短头":   {0x40, 1, 2, 3, 4, 5, 6, 7, 8},
		"长头截断": {0xc0, 0, 0, 0, 1, 8},
		"未知版本": append([]byte{0xc0, 0xaa, 0xbb, 0xcc, 0xdd, 4, 1, 2, 3, 4, 0, 0, 0x41, 0x00}, make([]byte, 64)...),
		"空包":   {},
	} {
		var s QUICSniffer
		r, done := s.Add(p)
		if !done || r.Protocol != "" {
			t.Errorf("%s：done=%v r=%+v", name, done, r)
		}
		// done 之后结论不变
		if r2, d2 := s.Add(p); !d2 || r2 != r {
			t.Errorf("%s：再喂结论变了", name)
		}
	}
}

func TestQUICVarint(t *testing.T) {
	for _, c := range []struct {
		b    []byte
		want uint64
	}{
		{[]byte{0x25}, 37},
		{[]byte{0x7b, 0xbd}, 15293},
		{[]byte{0x9d, 0x7f, 0x3e, 0x7d}, 494878333},
		{[]byte{0xc2, 0x19, 0x7c, 0x5e, 0xff, 0x14, 0xe8, 0x8c}, 151288809941952652},
	} {
		r := &reader{b: c.b}
		if got := quicVarint(r); got != c.want || r.bad || len(r.b) != 0 {
			t.Errorf("% x → %d，要 %d", c.b, got, c.want)
		}
	}
	if r := (&reader{b: []byte{0x40}}); quicVarint(r) != 0 || !r.bad {
		t.Error("截断的变长整数应置 bad")
	}
}
