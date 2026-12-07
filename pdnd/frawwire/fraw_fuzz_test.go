package frawwire

import (
	"net"
	"testing"
	"time"
)

// FuzzFrawWire 对 Fraw 信令 JSON 解码与连接目标请求读取做模糊测试。
func FuzzFrawWire(f *testing.F) {
	f.Add([]byte(`{"version":1,"user":"u1","challenge":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","sdp":"v=0","proof":"abc"}`), []byte{1, CommandTCP, 1, 127, 0, 0, 1, 0, 80})
	f.Add([]byte(`{"version":1,"challenge":"abc"}`), []byte{1, CommandUDP, 3, 4, 'a', '.', 'c', 'o', 0, 53})
	f.Add([]byte(`{"version":1,"version":2}`), []byte{0, 99})

	f.Fuzz(func(t *testing.T, sigData, reqData []byte) {
		if len(sigData) <= maxSignalBody+16 {
			var offer SignalOffer
			_ = decodeSignalBytes(sigData, &offer)
			var ch SignalChallenge
			_ = decodeSignalBytes(sigData, &ch)
			var ans SignalAnswer
			_ = decodeSignalBytes(sigData, &ans)
		}

		if len(reqData) <= 512 {
			c1, c2 := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = c2.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
				_, _ = c2.Write(reqData)
				_ = c2.Close()
			}()
			_, _, _ = ReadRequest(c1)
			_ = c1.Close()
			<-done
		}
	})
}
