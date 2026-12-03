package streamframe

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"

	"github.com/sagernet/sing/common/uot"
)

func TestPacketLimitsPreserveNextDatagram(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	target := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53}
	sender := uot.NewConn(right, uot.Request{})
	receiver := &packetConn{PacketConn: uot.NewConn(left, uot.Request{})}
	done := make(chan error, 1)
	go func() {
		for _, payload := range [][]byte{bytes.Repeat([]byte{1}, MaxDatagram+1), []byte("next")} {
			if _, err := sender.WriteTo(payload, target); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	if _, _, err := receiver.ReadFrom(make([]byte, MaxDatagram)); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("超长包=%v", err)
	}
	b := make([]byte, MaxDatagram)
	n, addr, err := receiver.ReadFrom(b)
	if err != nil || string(b[:n]) != "next" || addr.String() != target.String() {
		t.Fatalf("下一包=%q addr=%v err=%v", b[:n], addr, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := receiver.WriteTo(make([]byte, 65536), target); err == nil {
		t.Fatal("编码前未拒绝溢出报文")
	}
}
