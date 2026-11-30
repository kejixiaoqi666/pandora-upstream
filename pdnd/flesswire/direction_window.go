package flesswire

import (
	"context"
	"math"
	"net"
	"sync"
)

const (
	directionWindowBytes   = 1 << 20
	directionWindowRecords = 256
	directionOwnerBytes    = 32 << 20
)

// directionBudget与逻辑owner同寿命；额度按仍持有的底层记录计，不按已确认前缀计。
type directionBudget struct {
	mu     sync.Mutex
	used   int
	notify chan struct{}
}

func newDirectionBudget() *directionBudget { return &directionBudget{notify: make(chan struct{})} }

func (b *directionBudget) reserve(size int) (bool, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if size > directionOwnerBytes-b.used {
		return false, b.notify
	}
	b.used += size
	return true, b.notify
}

func (b *directionBudget) release(size int) {
	if size == 0 {
		return
	}
	b.mu.Lock()
	b.used -= size
	close(b.notify)
	b.notify = make(chan struct{})
	b.mu.Unlock()
}

type directionWindow struct {
	mu         sync.Mutex
	budget     *directionBudget
	records    []directionFrame
	bytes      int
	acked      uint64
	tail       uint64
	exposed    uint64
	fin        bool
	finExposed bool
	closed     bool
	notify     chan struct{}
}

func newDirectionWindow(budget *directionBudget) *directionWindow {
	return &directionWindow{budget: budget, notify: make(chan struct{})}
}

func (w *directionWindow) signalLocked() { close(w.notify); w.notify = make(chan struct{}) }

// append等待窗口及owner额度，不丢弃尚未确认的数据；调用者负责整次Write的串行化。
func (w *directionWindow) append(ctx context.Context, payload []byte) (uint64, error) {
	if len(payload) == 0 || len(payload) > directionPayloadMax {
		return 0, errDirectionTicket
	}
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		w.mu.Lock()
		if w.closed || w.fin {
			w.mu.Unlock()
			return 0, net.ErrClosed
		}
		if w.tail > math.MaxUint64-uint64(len(payload)) {
			w.mu.Unlock()
			return 0, errDirectionTicket
		}
		changed := w.notify
		var budgetChanged <-chan struct{}
		if w.bytes+len(payload) <= directionWindowBytes && len(w.records) < directionWindowRecords {
			ok, wait := w.budget.reserve(len(payload))
			budgetChanged = wait
			if ok {
				offset := w.tail
				w.records = append(w.records, directionFrame{kind: directionData, offset: offset, payload: append([]byte(nil), payload...)})
				w.tail += uint64(len(payload))
				w.bytes += len(payload)
				w.signalLocked()
				w.mu.Unlock()
				return offset, nil
			}
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-changed:
		case <-budgetChanged:
		}
	}
}

// next返回副本，ACK释放原记录后不会使正在写入的负载失效。暴露范围供ACK边界校验。
func (w *directionWindow) next(ctx context.Context, offset uint64) (directionFrame, error) {
	for {
		if err := ctx.Err(); err != nil {
			return directionFrame{}, err
		}
		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			return directionFrame{}, net.ErrClosed
		}
		if offset < w.acked || offset > w.tail {
			w.mu.Unlock()
			return directionFrame{}, errDirectionTicket
		}
		for _, record := range w.records {
			end := record.offset + uint64(len(record.payload))
			if offset >= record.offset && offset < end {
				frame := directionFrame{kind: directionData, offset: offset, payload: append([]byte(nil), record.payload[offset-record.offset:]...)}
				w.exposed = max(w.exposed, end)
				w.mu.Unlock()
				return frame, nil
			}
		}
		if offset == w.tail && w.fin {
			w.finExposed = true
			w.mu.Unlock()
			return directionFrame{kind: directionFIN, offset: offset}, nil
		}
		changed := w.notify
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return directionFrame{}, ctx.Err()
		case <-changed:
		}
	}
}

// acknowledge仅释放整个已确认记录；部分ACK仍保留原分配，不能虚减内存预算。
func (w *directionWindow) acknowledge(offset uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.acknowledgeLocked(offset)
}

// resume 与路径准入同一临界区调用；失败不得替换旧路径或消费票据。
func (w *directionWindow) resume(offset uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if offset < w.acked {
		return errDirectionTicket
	}
	return w.acknowledgeLocked(offset)
}

func (w *directionWindow) acknowledgeLocked(offset uint64) error {
	if w.closed {
		return net.ErrClosed
	}
	if offset > w.exposed {
		return errDirectionTicket
	}
	if offset <= w.acked {
		return nil
	}
	w.acked = offset
	freed, count := 0, 0
	for _, record := range w.records {
		if record.offset+uint64(len(record.payload)) > offset {
			break
		}
		freed += len(record.payload)
		w.records[count] = directionFrame{}
		count++
	}
	w.records = w.records[count:]
	w.bytes -= freed
	w.budget.release(freed)
	w.signalLocked()
	return nil
}

func (w *directionWindow) acknowledgeFIN(offset uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.fin || !w.finExposed || offset != w.tail {
		return errDirectionTicket
	}
	return w.acknowledgeLocked(offset)
}

func (w *directionWindow) finish() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return net.ErrClosed
	}
	w.fin = true
	w.signalLocked()
	return nil
}

func (w *directionWindow) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	w.budget.release(w.bytes)
	w.bytes, w.records = 0, nil
	w.signalLocked()
}
