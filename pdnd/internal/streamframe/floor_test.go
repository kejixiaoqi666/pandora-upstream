package streamframe

import (
	"net"
	"testing"
	"time"
)

type flooredConn struct {
	net.Conn
	floor time.Duration
}

func (c flooredConn) HalfCloseFloor() time.Duration { return c.floor }

// 承载声明的单向收尾下限必须穿过 Stream 交给转发；没有声明时为 0。
func TestStreamForwardsHalfCloseFloor(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	if got := (&Stream{Conn: flooredConn{Conn: left, floor: 5 * time.Second}}).HalfCloseFloor(); got != 5*time.Second {
		t.Fatalf("下限=%v，期望 5s", got)
	}
	if got := (&Stream{Conn: right}).HalfCloseFloor(); got != 0 {
		t.Fatalf("没有声明的承载下限=%v，期望 0", got)
	}
}
