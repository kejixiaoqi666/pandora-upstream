package session

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sagernet/sing/common/logger"
)

func TestIncomingStreamLimitClosesSession(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	started := make(chan struct{}, 2)
	server := NewServerSession(right, func(stream *Stream) {
		started <- struct{}{}
		_, _ = io.Copy(io.Discard, stream)
	}, defaultPadding(), logger.NOP())
	server.MaxIncomingStreams = 2
	done := make(chan struct{})
	go func() { server.Run(); close(done) }()
	writeFrame := func(kind byte, id uint32, data []byte) {
		t.Helper()
		b := make([]byte, 7+len(data))
		b[0] = kind
		binary.BigEndian.PutUint32(b[1:], id)
		binary.BigEndian.PutUint16(b[5:], uint16(len(data)))
		copy(b[7:], data)
		_ = left.SetWriteDeadline(time.Now().Add(time.Second))
		if _, err := left.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	// 不发送 v2，避免服务端应答 SETTINGS；只检验未读目标的并发子流上限。
	writeFrame(cmdSettings, 0, []byte("padding-md5="+defaultPadding().Load().Md5))
	for id := uint32(1); id <= 2; id++ {
		writeFrame(cmdSYN, id, nil)
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("子流未启动")
		}
	}
	writeFrame(cmdSYN, 3, nil)
	select {
	case <-done:
	case <-time.After(time.Second):
		_ = server.Close()
		t.Fatal("超限后会话未结束")
	}
	select {
	case <-started:
		t.Fatal("超限后仍启动新任务")
	default:
	}
}
