package flesswire

import (
	"net"
)

// confirm 在方向握手已成功且截止已清除后调用。准入和握手完成是不同事实。
// 返回的fresh只允许宿主启动一次内层AnyTLS，不随下行更换重新提交目标。
func (o *directionOwner) confirm(pair *directionPair, claims DirectionClaims, gate *directionGate, offset uint64, start func(net.Conn) *directionStream) (*directionStream, bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.sessions[pair.key] != pair {
		return nil, false, net.ErrClosed
	}
	select {
	case <-gate.done:
		return nil, false, net.ErrClosed
	default:
	}
	if claims.Direction == DirectionUp {
		if pair.up != gate || pair.upReady || offset != 0 {
			return nil, false, errDirectionTicket
		}
		pair.upReady = true
	} else {
		if pair.down != gate || pair.downReady || claims.Generation != pair.generation {
			return nil, false, errDirectionTicket
		}
		pair.downReady, pair.downOffset = true, offset
	}
	if !pair.upReady || !pair.downReady {
		return nil, false, nil
	}
	fresh := pair.logical == nil
	if fresh {
		if pair.generation != 1 || pair.downOffset != 0 || start == nil {
			return nil, false, errDirectionTicket
		}
		pair.logical = start(pair.up)
	}
	if pair.logical == nil {
		return nil, false, errDirectionTicket
	}
	if err := pair.logical.attachDownlink(pair.down, pair.generation, pair.downOffset); err != nil {
		return nil, false, err
	}
	return pair.logical, fresh, nil
}
