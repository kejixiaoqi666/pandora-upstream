package flesswire

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"time"

	"github.com/aegispanel/nodeagent/internal/streamframe"
)

// directionHandshake只在显式asymmetric配置且已经验证REALITY/carrier后使用。
// 回调必须完成原子准入，不得在回调里等待另一方向或启动尚未确认的字节流。
func acceptDirection(ctx context.Context, conn net.Conn, admit func([]byte, uint64) error) error {
	return directionHandshake(ctx, conn, func() error {
		var request [directionTicketSize + 8]byte
		if _, err := io.ReadFull(conn, request[:]); err != nil {
			return err
		}
		if admit == nil {
			return errDirectionTicket
		}
		err := admit(request[:directionTicketSize], binary.BigEndian.Uint64(request[directionTicketSize:]))
		status := byte(0)
		if err != nil {
			status = 1
		}
		if writeErr := streamframe.WriteAll(conn, []byte{1, status}); writeErr != nil {
			return writeErr
		}
		return err
	})
}

func connectDirection(ctx context.Context, conn net.Conn, ticket []byte, offset uint64) error {
	return directionHandshake(ctx, conn, func() error {
		if len(ticket) != directionTicketSize {
			return errDirectionTicket
		}
		var request [directionTicketSize + 8]byte
		copy(request[:], ticket)
		binary.BigEndian.PutUint64(request[directionTicketSize:], offset)
		if err := streamframe.WriteAll(conn, request[:]); err != nil {
			return err
		}
		var response [2]byte
		if _, err := io.ReadFull(conn, response[:]); err != nil {
			return err
		}
		if response != [2]byte{1, 0} {
			return errDirectionTicket
		}
		return nil
	})
}

func directionHandshake(ctx context.Context, conn net.Conn, exchange func() error) error {
	if ctx == nil || conn == nil {
		return errDirectionTicket
	}
	deadline := time.Now().Add(10 * time.Second)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return errDirectionTicket
	}
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = conn.Close(); close(done) })
	err := exchange()
	if !stop() {
		<-done
	}
	if ctx.Err() != nil {
		_ = conn.Close()
		return ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return errDirectionTicket
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return errDirectionTicket
	}
	return nil
}
