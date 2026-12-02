package flesswire

import (
	"io"
	"sync"
	"sync/atomic"
)

// directionReceiver只在逻辑读者消费新字节后前进；下行换路不能重置该位置。
// consume可能阻塞，调用方须保证关闭逻辑连接可以打断它。
type directionReceiver struct {
	mu       sync.Mutex
	next     uint64
	fin      bool
	consumed atomic.Uint64
}

func (r *directionReceiver) accept(frame directionFrame, consume func([]byte) error) (uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !frame.valid() || (frame.kind != directionData && frame.kind != directionFIN) {
		return r.next, errDirectionTicket
	}
	if frame.kind == directionFIN {
		if frame.offset != r.next {
			return r.next, errDirectionTicket
		}
		r.fin = true
		return r.next, io.EOF
	}
	end := frame.offset + uint64(len(frame.payload))
	if frame.offset > r.next {
		return r.next, errDirectionTicket
	}
	if end <= r.next {
		return r.next, nil
	}
	if r.fin || consume == nil {
		return r.next, errDirectionTicket
	}
	payload := frame.payload[r.next-frame.offset:]
	if err := consume(payload); err != nil {
		return r.next, err
	}
	r.next = end
	r.consumed.Store(end)
	return r.next, nil
}

func (r *directionReceiver) position() uint64 {
	return r.consumed.Load()
}
