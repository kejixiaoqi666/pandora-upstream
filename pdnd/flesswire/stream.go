package flesswire

import (
	"context"
	"net"

	"github.com/aegispanel/nodeagent/internal/streamframe"
)

// Stream 在 AnyTLS 子流中使用共用的数据/确认/方向 FIN 契约，不改变 AnyTLS 自身帧。
type Stream = streamframe.Stream

var ErrTargetRefused = streamframe.ErrTargetRefused

func ConfirmStream(ctx context.Context, conn net.Conn) (*Stream, error) {
	return streamframe.Confirm(ctx, conn)
}

func AcceptStream(conn net.Conn, accepted bool) (*Stream, error) {
	return streamframe.Accept(conn, accepted)
}
