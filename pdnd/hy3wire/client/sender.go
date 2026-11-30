package hy3client

import (
	"context"
	"net"
	"sync"
)

const datagramSendQueue = 64

type datagramSend struct {
	data        []byte
	ctx         context.Context
	association <-chan struct{}
}

// datagramSender 将不可取消的 QUIC SendDatagram 隔离到每路径唯一任务。
// 成功表示进入有界本地队列，不承诺远端收到；UDP 允许后续丢包。
type datagramSender struct {
	queue chan datagramSend
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
}

func newDatagramSender(send func([]byte) error) *datagramSender {
	s := &datagramSender{queue: make(chan datagramSend, datagramSendQueue), stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		for {
			select {
			case <-s.stop:
				return
			case packet := <-s.queue:
				select {
				case <-s.stop:
					return
				case <-packet.ctx.Done():
					continue
				case <-packet.association:
					continue
				default:
				}
				// 单包错误按 UDP 语义丢包；连接关闭由 QUIC 生命周期观察者通知。
				_ = send(packet.data)
			}
		}
	}()
	return s
}

func (s *datagramSender) Send(ctx context.Context, association <-chan struct{}, data []byte) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-association:
		return net.ErrClosed
	case <-s.stop:
		return net.ErrClosed
	default:
	}
	packet := datagramSend{data: append([]byte(nil), data...), ctx: ctx, association: association}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-association:
		return net.ErrClosed
	case <-s.stop:
		return net.ErrClosed
	case s.queue <- packet:
		return nil
	}
}

// 调用方须先关闭 QUIC，解开已有阻塞的底层发送，再等待任务退出。
func (s *datagramSender) Close() { s.once.Do(func() { close(s.stop) }); <-s.done }
