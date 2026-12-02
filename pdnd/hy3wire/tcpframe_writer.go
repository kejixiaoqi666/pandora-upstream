package hy3wire

import (
	"encoding/binary"
	"io"
	"sync"
)

// frameWriter 把「长度 u16 ‖ QUIC 包」的帧攒成一块再写：每个包单独 Write 会各占一条
// TLS 记录加一次系统调用（服务端 CPU 的大头，见 docs/perf/2026-11-16-client-protocol-comparison.md）。
// 单独一个写协程：上一块还在写的时候后到的帧自然并进下一块，空闲时一个包也立刻发，
// 不为凑批多等一刻。写出错记下来，之后的 write 都返回它。
const (
	// frameWriterMaxPending 是待写字节上限：写协程落后时 write 阻塞（与直接写
	// 阻塞在 TLS 上同义的背压），不无限攒内存。
	frameWriterMaxPending = 48 << 10
	// frameWriterKeep 是复用缓冲的容量上限：须容得下上限加一帧再加 append 的增长余量，
	// 否则忙时每块都要重新分配；空闲连接最多留一块这么大的缓冲。
	frameWriterKeep = 96 << 10
)

type frameWriter struct {
	w      io.Writer
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	spare  []byte
	err    error
	closed bool
}

func newFrameWriter(w io.Writer) *frameWriter {
	f := &frameWriter{w: w}
	f.cond = sync.NewCond(&f.mu)
	go f.loop()
	return f
}

// write 入队一帧；只在待写过多时等，出错或已关闭时返回错误。
func (f *frameWriter) write(p []byte) error {
	if len(p) > TCPFrameMax {
		return errFrameTooLarge
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for len(f.buf) >= frameWriterMaxPending && f.err == nil && !f.closed {
		f.cond.Wait()
	}
	if f.err != nil {
		return f.err
	}
	if f.closed {
		return io.ErrClosedPipe
	}
	f.buf = binary.BigEndian.AppendUint16(f.buf, uint16(len(p)))
	f.buf = append(f.buf, p...)
	f.cond.Broadcast()
	return nil
}

func (f *frameWriter) loop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for {
		for len(f.buf) == 0 && !f.closed {
			f.cond.Wait()
		}
		if len(f.buf) == 0 {
			return
		}
		out := f.buf
		f.buf, f.spare = f.spare[:0], nil
		f.mu.Unlock()
		_, err := f.w.Write(out)
		f.mu.Lock()
		if cap(out) <= frameWriterKeep {
			f.spare = out[:0]
		}
		if err != nil {
			f.err = err
			f.buf = nil
			f.cond.Broadcast()
			return
		}
		f.cond.Broadcast()
	}
}

// close 停写协程；已入队的帧先写完（连接被关时那次写会出错并结束）。
func (f *frameWriter) close() {
	f.mu.Lock()
	f.closed = true
	f.cond.Broadcast()
	f.mu.Unlock()
}
