package outbound

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
)

type flessFragmentRecorder struct {
	net.Conn
	writes  [][]byte
	failAt  int
	shortAt int
}

func (r *flessFragmentRecorder) Write(b []byte) (int, error) {
	r.writes = append(r.writes, append([]byte(nil), b...))
	if len(r.writes) == r.failAt {
		return 0, io.ErrClosedPipe
	}
	if len(r.writes) == r.shortAt {
		return len(b) - 1, nil
	}
	return len(b), nil
}

func TestFlessFragmentOnlyFirstClientHello(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		raw := &flessFragmentRecorder{}
		conn := flessHandshakeConn(raw, enabled)
		hello := make([]byte, 200)
		hello[0], hello[1], hello[2], hello[4], hello[5] = 22, 3, 1, 195, 1
		if n, err := conn.Write(hello); err != nil || n != len(hello) {
			t.Fatalf("首包写入=%d/%v", n, err)
		}
		if _, err := conn.Write(hello); err != nil {
			t.Fatal(err)
		}
		want := 2
		if enabled {
			want = 3
		}
		if len(raw.writes) != want || !bytes.Equal(bytes.Join(raw.writes, nil), append(append([]byte(nil), hello...), hello...)) {
			t.Fatal("分写次数或字节发生变化")
		}
		if enabled && (len(raw.writes[0]) != 64 || len(raw.writes[1]) != 136) {
			t.Fatal("首包没有按固定边界分写")
		}
	}
}

func TestFlessFragmentRejectsNonHelloAndPreservesWriteError(t *testing.T) {
	raw := &flessFragmentRecorder{}
	conn := flessHandshakeConn(raw, true)
	if n, err := conn.Write(make([]byte, 200)); n != 0 || err == nil || len(raw.writes) != 0 {
		t.Fatal("非ClientHello首包被写出")
	}
	raw = &flessFragmentRecorder{failAt: 2}
	conn = flessHandshakeConn(raw, true)
	hello := make([]byte, 200)
	hello[0], hello[1], hello[2], hello[4], hello[5] = 22, 3, 1, 195, 1
	if n, err := conn.Write(hello); n != 64 || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("第二段写失败=%d/%v", n, err)
	}
}

func TestFlessFragmentShortWrite(t *testing.T) {
	for _, stage := range []int{1, 2} {
		raw := &flessFragmentRecorder{shortAt: stage}
		conn := flessHandshakeConn(raw, true)
		hello := make([]byte, 200)
		hello[0], hello[1], hello[2], hello[4], hello[5] = 22, 3, 1, 195, 1
		want := 63
		if stage == 2 {
			want = 199
		}
		if n, err := conn.Write(hello); n != want || !errors.Is(err, io.ErrShortWrite) || len(raw.writes) != stage {
			t.Fatalf("第%d段短写=%d/%v，写次数=%d", stage, n, err, len(raw.writes))
		}
	}
}

func TestFlessFragmentConfig(t *testing.T) {
	cfg := flessAsymmetricFixture()
	cfg["fragment"] = true
	cfg["downlink"].(map[string]any)["fragment"] = true
	if _, _, err := parseFlessConfig(cfg); err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{nil, 1, "true"} {
		for _, down := range []bool{false, true} {
			cfg := flessAsymmetricFixture()
			if down {
				cfg["downlink"].(map[string]any)["fragment"] = value
			} else {
				cfg["fragment"] = value
			}
			if _, _, err := parseFlessConfig(cfg); err == nil {
				t.Fatal("分写开关接受了非法类型")
			}
		}
	}
}

func TestFlessFragmentHandshakeCancellation(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	defer left.Close()
	ctx, cancel := context.WithCancel(t.Context())
	finish := guardHandshake(ctx, left)
	defer finish()
	conn := flessHandshakeConn(left, true)
	hello := make([]byte, 200)
	hello[0], hello[1], hello[2], hello[4], hello[5] = 22, 3, 1, 195, 1
	done := make(chan error, 1)
	go func() { _, err := conn.Write(hello); done <- err }()
	var first [64]byte
	if _, err := io.ReadFull(right, first[:]); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("第二段写入没有响应取消")
	}
}
