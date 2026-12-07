package flesswire

import (
	"bytes"
	"testing"
	"time"
)

// FuzzFlessWire 对 Fless 方向帧、中继头与方向票据解码/验签做模糊测试。
func FuzzFlessWire(f *testing.F) {
	var scope [16]byte
	scope[0] = 1
	f.Add(make([]byte, 44), scope[:], "pw")
	f.Add([]byte{directionData, 0, 0, 0, 0, 0, 0, 0, 0, 0, 4, 'a', 'b', 'c', 'd'}, scope[:], "pw")
	f.Add(make([]byte, directionTicketSize), scope[:], "pw")

	f.Fuzz(func(t *testing.T, data, scopeSlice []byte, password string) {
		var sc [16]byte
		copy(sc[:], scopeSlice)
		if sc == [16]byte{} {
			sc[0] = 1
		}

		_, _ = readDirectionFrame(bytes.NewReader(data))
		_, _ = readRelayHeader(bytes.NewReader(data), sc)
		_, _ = decodeDirectionTicket(data)
		_, _ = verifyDirectionTicket(data, password, sc, time.Unix(1800000000, 0))
	})
}
