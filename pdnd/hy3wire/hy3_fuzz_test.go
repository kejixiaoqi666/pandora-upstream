package hy3wire

import (
	"bufio"
	"bytes"
	"testing"
	"time"
)

// FuzzHy3Wire 对 HY3 TCP 帧、FEC 解码与 obfs2 解包做模糊测试，确保畸形输入不崩溃、不越界。
func FuzzHy3Wire(f *testing.F) {
	f.Add([]byte{0x00, 0x05, 1, 2, 3, 4, 5}, "k=8", uint16(1), uint8(0))
	f.Add([]byte{0x40, 0x01, 0xAA, 0xBB}, "k=32", uint16(65535), uint8(255))
	f.Add([]byte{0x00, 0x01, 0xFF, 0x02, 0x00, 0x03, 0x01, 0x02, 0x03}, "bad", uint16(0), uint8(1))

	o, _ := NewObfs2("fuzz-secret")
	dec := &FECDecoder{}
	rg := NewReplayGuard(Obfs2ReplayWindow)
	df := &DupFilter{}

	f.Fuzz(func(t *testing.T, data []byte, fecParam string, pktID uint16, fragID uint8) {
		_ = ParseFECParam(fecParam)
		_ = df.Seen(pktID, fragID)

		var buf [TCPFrameMax]byte
		_, _ = readFrame(bufio.NewReader(bytes.NewReader(data)), buf[:])

		_ = dec.Feed(data, func([]byte) {})

		if o != nil && len(data) <= 4096 {
			cp := append([]byte(nil), data...)
			if _, ts, nonce, ok := o.Open(cp); ok {
				_ = rg.Accept(nonce, ts, time.Unix(1800000000, 0))
			}
		}
	})
}
