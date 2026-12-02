// Package streamframe 为 Fless 和 Fraw 提供共同的逐目标确认、数据分帧与方向 FIN。
package streamframe

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const maxPayload = 16384

// frameBufPool 借还写帧用的合并缓冲，空闲的子流不占。
var frameBufPool = sync.Pool{New: func() any { b := make([]byte, 0, 3+maxPayload); return &b }}

var ErrTargetRefused = errors.New("目标连接未确认")
var errFrame = errors.New("子流帧不合法")

// Stream 在一条已认证的独立子流上保留应用层的双向关闭语义。
type Stream struct {
	net.Conn
	readMu    sync.Mutex
	remaining int
	readEOF   bool
	writeMu   sync.Mutex
	writeEOF  bool
}

func Confirm(ctx context.Context, conn net.Conn) (*Stream, error) {
	if ctx == nil || conn == nil {
		return nil, ErrTargetRefused
	}
	if err := ctx.Err(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	deadline := time.Now().Add(15 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, ErrTargetRefused
	}
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = conn.Close(); close(canceled) })
	var status [2]byte
	_, err := io.ReadFull(conn, status[:])
	if !stop() {
		<-canceled
	}
	if ctx.Err() != nil {
		_ = conn.Close()
		return nil, ctx.Err()
	}
	if err != nil || status != [2]byte{1, 0} {
		_ = conn.Close()
		return nil, ErrTargetRefused
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, ErrTargetRefused
	}
	return &Stream{Conn: conn}, nil
}

func Accept(conn net.Conn, accepted bool) (*Stream, error) {
	if conn == nil {
		return nil, ErrTargetRefused
	}
	status := byte(0)
	if !accepted {
		status = 1
	}
	if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		_ = conn.Close()
		return nil, ErrTargetRefused
	}
	err := WriteAll(conn, []byte{1, status})
	clearErr := conn.SetWriteDeadline(time.Time{})
	if err != nil || clearErr != nil || !accepted {
		_ = conn.Close()
		return nil, ErrTargetRefused
	}
	return &Stream{Conn: conn}, nil
}

func (s *Stream) Read(p []byte) (int, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if s.readEOF {
		return 0, io.EOF
	}
	if s.remaining == 0 {
		var header [3]byte
		if _, err := io.ReadFull(s.Conn, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		s.remaining = int(binary.BigEndian.Uint16(header[1:]))
		if header[0] == 0 && s.remaining == 0 {
			s.readEOF = true
			return 0, io.EOF
		}
		if header[0] != 1 || s.remaining == 0 || s.remaining > maxPayload {
			_ = s.Close()
			return 0, errFrame
		}
	}
	n, err := s.Conn.Read(p[:min(len(p), s.remaining)])
	s.remaining -= n
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func (s *Stream) Write(p []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.writeEOF {
		return 0, io.ErrClosedPipe
	}
	written := 0
	for written < len(p) {
		n := min(maxPayload, len(p)-written)
		// 帧头与载荷合成一次写：承载是按消息收发的 DataChannel，分两次写就是两条 SCTP 消息，
		// 每个 UDP 数据报白白多一条小消息，消息条数成了吞吐上限（Fraw UDP 约 550 包/秒）。
		fb := frameBufPool.Get().(*[]byte)
		frame := append((*fb)[:0], 1, byte(n>>8), byte(n))
		frame = append(frame, p[written:written+n]...)
		err := WriteAll(s.Conn, frame)
		*fb = frame[:0]
		frameBufPool.Put(fb)
		if err != nil {
			_ = s.Close()
			return written, err
		}
		written += n
	}
	return written, nil
}

func (s *Stream) CloseWrite() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.writeEOF {
		return nil
	}
	s.writeEOF = true
	if err := WriteAll(s.Conn, []byte{0, 0, 0}); err != nil {
		_ = s.Close()
		return err
	}
	return nil
}

// HalfCloseFloor 透传底层承载声明的单向收尾下限（core.HalfCloseFloor）；内嵌接口不会提升底层的方法。
func (s *Stream) HalfCloseFloor() time.Duration {
	if f, ok := s.Conn.(interface{ HalfCloseFloor() time.Duration }); ok {
		return f.HalfCloseFloor()
	}
	return 0
}

// WriteAll 拒绝违反 io.Writer 契约的短写，防止分帧头部与负载错位。
func WriteAll(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n <= 0 || n > len(p) {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}
