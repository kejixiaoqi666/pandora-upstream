package flesswire

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/internal/nativewire/anytls/pipe"
	"github.com/aegispanel/nodeagent/internal/streamframe"
)

// directionStream是已经认证配对后的逻辑字节流；真实路径的认证由directionOwner拥有。
// server下行可续接，client上行不可替换，任何上行失败终止该逻辑流。
type directionStream struct {
	ctx           context.Context
	cancel        context.CancelFunc
	server        bool
	up            net.Conn
	reader        *pipe.PipeReader
	writer        *pipe.PipeWriter
	window        *directionWindow
	receiver      directionReceiver
	writeMu       sync.Mutex
	upMu          sync.Mutex
	mu            sync.Mutex
	down          net.Conn
	downCancel    context.CancelFunc
	downDone      chan struct{}
	generation    uint64
	closed        bool
	readEOF       bool
	writeEOF      bool
	finACK        chan struct{}
	finACKOnce    sync.Once
	writeOffset   uint64
	writeDeadline pipe.PipeDeadline
	once          sync.Once
	wg            sync.WaitGroup
}

func newDirectionStream(parent context.Context, up net.Conn, server bool, budget *directionBudget) *directionStream {
	ctx, cancel := context.WithCancel(parent)
	reader, writer := pipe.Pipe()
	s := &directionStream{ctx: ctx, cancel: cancel, server: server, up: up, reader: reader, writer: writer, writeDeadline: pipe.MakePipeDeadline(), finACK: make(chan struct{})}
	if server {
		s.window = newDirectionWindow(budget)
	}
	s.wg.Add(1)
	if server {
		go func() { defer s.wg.Done(); s.readUplink() }()
	} else {
		// 服务端不应在上行路径发送数据；仍读取以观察真实上行socket断开。
		go func() {
			defer s.wg.Done()
			var b [1]byte
			_, _ = up.Read(b[:])
			s.abort()
		}()
	}
	go func() { <-ctx.Done(); s.abort() }()
	return s
}

func (s *directionStream) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	return s.reader.Read(b)
}

func (s *directionStream) writeContext() (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(s.ctx)
	done, exited := make(chan struct{}), make(chan struct{})
	deadline := s.writeDeadline.Wait()
	// 已过期的截止同步检查，不能依赖新goroutine是否来得及运行。
	select {
	case <-deadline:
		cancel(os.ErrDeadlineExceeded)
	default:
	}
	go func() {
		defer close(exited)
		select {
		case <-deadline:
			cancel(os.ErrDeadlineExceeded)
		case <-ctx.Done():
		case <-done:
		}
	}()
	return ctx, func() { close(done); cancel(nil); <-exited }
}

func (s *directionStream) Write(b []byte) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.ctx.Err() != nil || s.writeEOF {
		return 0, net.ErrClosed
	}
	ctx, stop := s.writeContext()
	defer stop()
	n := 0
	for n < len(b) {
		chunk := b[n:min(n+directionPayloadMax, len(b))]
		var err error
		if s.server {
			_, err = s.window.append(ctx, chunk)
		} else {
			frame := directionFrame{kind: directionData, offset: s.writeOffset, payload: chunk}
			err = s.writeUplink(ctx, frame)
		}
		if err != nil {
			if ctx.Err() != nil {
				err = context.Cause(ctx)
			}
			return n, err
		}
		s.writeOffset += uint64(len(chunk))
		n += len(chunk)
	}
	return n, nil
}

func (s *directionStream) writeUplink(ctx context.Context, frame directionFrame) error {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	// 不可恢复的上行写失败不能留下半帧，必须终止整个会话。
	stopped := context.AfterFunc(ctx, func() { s.abort() })
	err := writeDirectionFrame(s.up, frame)
	stopped()
	if err != nil {
		s.abort()
	}
	return err
}

func (s *directionStream) CloseWrite() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.ctx.Err() != nil {
		return net.ErrClosed
	}
	if s.writeEOF {
		return nil
	}
	s.writeEOF = true
	if s.server {
		if err := s.window.finish(); err != nil {
			return err
		}
		writeCtx, stop := s.writeContext()
		defer stop()
		ctx, cancel := context.WithTimeout(writeCtx, 30*time.Second)
		defer cancel()
		select {
		case <-s.finACK:
			return nil
		case <-ctx.Done():
			s.abort()
			return context.Cause(ctx)
		}
	}
	ctx, stop := s.writeContext()
	defer stop()
	return s.writeUplink(ctx, directionFrame{kind: directionFIN, offset: s.writeOffset})
}

func (s *directionStream) readUplink() {
	for {
		frame, err := readDirectionFrame(s.up)
		if err != nil {
			s.abort()
			return
		}
		if frame.kind == directionACK || frame.kind == directionFINACK {
			s.abort()
			return
		}
		_, err = s.receiver.accept(frame, func(b []byte) error { return streamframe.WriteAll(s.writer, b) })
		if errors.Is(err, io.EOF) {
			s.finishRead()
			continue
		}
		if err != nil {
			s.abort()
			return
		}
	}
}

// attachDownlink仅供宿主在票据和恢复offset通过准入检查后调用；代次严格递增。
// 服务端可以跳代：某代准入后还没接上就被下一代替换（见 directionOwner.abandon），逐代+1由owner的准入保证；客户端不跳代。
func (s *directionStream) attachDownlink(conn net.Conn, generation, offset uint64) error {
	if conn == nil {
		return errDirectionTicket
	}
	s.mu.Lock()
	// 服务端可以跳代（见上）；客户端每次迁移都只接下一代，逐代 +1 仍是客户端的不变量。
	if s.closed || generation <= s.generation || (!s.server && generation != s.generation+1) {
		s.mu.Unlock()
		return errDirectionTicket
	}
	if s.server {
		if err := s.window.resume(offset); err != nil {
			s.mu.Unlock()
			return err
		}
	} else if offset != s.receiver.position() {
		s.mu.Unlock()
		return errDirectionTicket
	}
	old, oldCancel := s.down, s.downCancel
	pathCtx, pathCancel := context.WithCancel(s.ctx)
	pathDone := make(chan struct{})
	s.down, s.generation, s.downCancel, s.downDone = conn, generation, pathCancel, pathDone
	s.wg.Add(1)
	s.mu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}
	if old != nil {
		_ = old.Close()
	}
	go func() {
		defer s.wg.Done()
		defer close(pathDone)
		defer pathCancel()
		defer conn.Close()
		if s.server {
			ackDone := make(chan struct{})
			go func() { defer close(ackDone); defer pathCancel(); s.readDownlinkACK(conn, generation) }()
			if !s.sendDownlink(pathCtx, conn, offset) {
				_ = conn.Close()
			}
			// FIN写入socket不代表读者已收到；等读者收FIN后关闭，不能抢先截断最后的ACK/FIN。
			<-ackDone
		} else {
			s.readDownlink(conn, generation)
		}
	}()
	return nil
}

func (s *directionStream) sendDownlink(ctx context.Context, conn net.Conn, offset uint64) bool {
	for {
		frame, err := s.window.next(ctx, offset)
		if err != nil {
			return false
		}
		if err := writeDirectionFrame(conn, frame); err != nil {
			return false
		}
		if frame.kind == directionFIN {
			return true
		}
		offset += uint64(len(frame.payload))
	}
}

// 下行ACK独立于上行数据读取，目标暂不读上传时仍能释放下行回放额度。
func (s *directionStream) readDownlinkACK(conn net.Conn, generation uint64) {
	for {
		frame, err := readDirectionFrame(conn)
		s.mu.Lock()
		current := s.down == conn && s.generation == generation && !s.closed
		if !current {
			s.mu.Unlock()
			return
		}
		if err == nil && frame.kind == directionACK {
			err = s.window.acknowledge(frame.offset)
		} else if err == nil && frame.kind == directionFINACK {
			err = s.window.acknowledgeFIN(frame.offset)
			if err == nil {
				s.finACKOnce.Do(func() { close(s.finACK) })
			}
		} else if err == nil {
			err = errDirectionTicket
		}
		s.mu.Unlock()
		if err != nil {
			if errors.Is(err, errDirectionTicket) {
				s.abort()
			}
			_ = conn.Close()
			return
		}
	}
}

func (s *directionStream) readDownlink(conn net.Conn, generation uint64) {
	for {
		frame, err := readDirectionFrame(conn)
		s.mu.Lock()
		current := s.down == conn && s.generation == generation && !s.closed
		s.mu.Unlock()
		if !current {
			return
		}
		if err != nil {
			// 传输中断可续接，但认证通道里的非法帧必须终止，不能悄悄降格为断路。
			if errors.Is(err, errDirectionTicket) {
				s.abort()
			}
			return
		}
		next, err := s.receiver.accept(frame, func(b []byte) error { return streamframe.WriteAll(s.writer, b) })
		if errors.Is(err, io.EOF) {
			s.finishRead()
			_ = writeDirectionFrame(conn, directionFrame{kind: directionFINACK, offset: next})
			return
		}
		if err != nil {
			s.abort()
			return
		}
		if err := writeDirectionFrame(conn, directionFrame{kind: directionACK, offset: next}); err != nil {
			return
		}
	}
}

func (s *directionStream) waitDownlink(ctx context.Context) error {
	s.mu.Lock()
	done := s.downDone
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ctx.Done():
		return net.ErrClosed
	}
}

func (s *directionStream) finishRead() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.readEOF = true
		_ = s.writer.Close()
	}
}

func (s *directionStream) abort() {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		down := s.down
		// 已消费的逻辑FIN不被随后socket关闭覆盖成ErrClosedPipe。
		if !s.readEOF {
			_ = s.reader.CloseWithError(net.ErrClosed)
		}
		_ = s.writer.CloseWithError(net.ErrClosed)
		s.mu.Unlock()
		s.cancel()
		_ = s.up.Close()
		if down != nil {
			_ = down.Close()
		}
		if s.window != nil {
			s.window.close()
		}
		s.writeDeadline.Set(time.Time{})
	})
}

func (s *directionStream) Close() error                      { s.abort(); s.wg.Wait(); return nil }
func (s *directionStream) LocalAddr() net.Addr               { return s.up.LocalAddr() }
func (s *directionStream) RemoteAddr() net.Addr              { return s.up.RemoteAddr() }
func (s *directionStream) SetReadDeadline(t time.Time) error { return s.reader.SetReadDeadline(t) }
func (s *directionStream) SetWriteDeadline(t time.Time) error {
	if s.ctx.Err() != nil {
		return net.ErrClosed
	}
	s.writeDeadline.Set(t)
	return nil
}
func (s *directionStream) SetDeadline(t time.Time) error {
	if err := s.SetReadDeadline(t); err != nil {
		return err
	}
	return s.SetWriteDeadline(t)
}
