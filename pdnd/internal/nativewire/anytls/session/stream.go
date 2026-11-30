package session

import (
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/internal/nativewire/anytls/pipe"
)

// Stream implements net.Conn
type Stream struct {
	id uint32

	sess *Session

	pipeR         *pipe.PipeReader
	pipeW         *pipe.PipeWriter
	writeDeadline pipe.PipeDeadline

	// 本仓库改动：上游 dieHook 由 CreateStream 在流登记后才写、dieErr 在 Read/Write 里无锁读，
	// 会话并发关闭时两者都是数据竞争。死亡状态与钩子改由 dieMu 保护，dieErr 原子读。
	dieMu   sync.Mutex
	died    bool
	dieHook func()
	dieErr  atomic.Pointer[error]

	reportOnce sync.Once
}

// newStream initiates a Stream struct
func newStream(id uint32, sess *Session) *Stream {
	s := new(Stream)
	s.id = id
	s.sess = sess
	s.pipeR, s.pipeW = pipe.Pipe()
	s.writeDeadline = pipe.MakePipeDeadline()
	return s
}

// Read implements net.Conn
func (s *Stream) Read(b []byte) (n int, err error) {
	n, err = s.pipeR.Read(b)
	if n == 0 {
		if dieErr := s.loadDieErr(); dieErr != nil {
			err = dieErr
		}
	}
	return
}

func (s *Stream) loadDieErr() error {
	if p := s.dieErr.Load(); p != nil {
		return *p
	}
	return nil
}

// markDead 只在第一次调用时记下死因并交出钩子。
func (s *Stream) markDead(err error) (hook func(), first bool) {
	s.dieMu.Lock()
	defer s.dieMu.Unlock()
	if s.died {
		return nil, false
	}
	s.died = true
	s.dieErr.Store(&err)
	hook, s.dieHook = s.dieHook, nil
	return hook, true
}

// setDieHook 在流已经结束时立即执行钩子，不会丢掉登记前就发生的关闭。
func (s *Stream) setDieHook(hook func()) {
	s.dieMu.Lock()
	if !s.died {
		s.dieHook = hook
		s.dieMu.Unlock()
		return
	}
	s.dieMu.Unlock()
	hook()
}

// Write implements net.Conn
func (s *Stream) Write(b []byte) (n int, err error) {
	select {
	case <-s.writeDeadline.Wait():
		return 0, os.ErrDeadlineExceeded
	default:
	}
	if dieErr := s.loadDieErr(); dieErr != nil {
		return 0, dieErr
	}
	n, err = s.sess.writeDataFrame(s.id, b)
	return
}

// Close implements net.Conn
func (s *Stream) Close() error {
	return s.closeWithError(io.ErrClosedPipe)
}

// closeLocally only closes Stream and don't notify remote peer
func (s *Stream) closeLocally() {
	hook, first := s.markDead(net.ErrClosed)
	if !first {
		return
	}
	s.pipeR.Close()
	if hook != nil {
		hook()
	}
}

func (s *Stream) closeWithError(err error) error {
	hook, first := s.markDead(err)
	if !first {
		return s.loadDieErr()
	}
	s.pipeR.Close()
	// 同步上游 v0.0.13：先发 FIN 再跑 dieHook。
	closeErr := s.sess.streamClosed(s.id)
	if hook != nil {
		hook()
	}
	return closeErr
}

func (s *Stream) SetReadDeadline(t time.Time) error {
	return s.pipeR.SetReadDeadline(t)
}

func (s *Stream) SetWriteDeadline(t time.Time) error {
	s.writeDeadline.Set(t)
	return nil
}

func (s *Stream) SetDeadline(t time.Time) error {
	s.SetWriteDeadline(t)
	return s.SetReadDeadline(t)
}

// LocalAddr satisfies net.Conn interface
func (s *Stream) LocalAddr() net.Addr {
	if ts, ok := s.sess.conn.(interface {
		LocalAddr() net.Addr
	}); ok {
		return ts.LocalAddr()
	}
	return nil
}

// RemoteAddr satisfies net.Conn interface
func (s *Stream) RemoteAddr() net.Addr {
	if ts, ok := s.sess.conn.(interface {
		RemoteAddr() net.Addr
	}); ok {
		return ts.RemoteAddr()
	}
	return nil
}

// HandshakeFailure should be called when Server fail to create outbound proxy
func (s *Stream) HandshakeFailure(err error) error {
	var once bool
	s.reportOnce.Do(func() {
		once = true
	})
	if once && err != nil && s.sess.peerVersion >= 2 {
		f := newFrame(cmdSYNACK, s.id)
		f.data = []byte(err.Error())
		if _, err := s.sess.writeControlFrame(f); err != nil {
			return err
		}
	}
	return nil
}

// HandshakeSuccess should be called when Server success to create outbound proxy
func (s *Stream) HandshakeSuccess() error {
	var once bool
	s.reportOnce.Do(func() {
		once = true
	})
	if once && s.sess.peerVersion >= 2 {
		if _, err := s.sess.writeControlFrame(newFrame(cmdSYNACK, s.id)); err != nil {
			return err
		}
	}
	return nil
}
