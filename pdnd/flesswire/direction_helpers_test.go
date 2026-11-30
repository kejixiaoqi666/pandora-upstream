package flesswire

import (
	"context"
	"net"
	"time"
)

// 测试用的无钩子包装：生产路径直接调 admitChecked / acceptOwnedDirectionLocked。

func (o *directionOwner) admit(wire []byte, password string, expected byte, conn net.Conn, now time.Time) (*directionPair, error) {
	return o.admitChecked(wire, password, expected, conn, now, nil)
}

func acceptOwnedDirection(ctx context.Context, owner *directionOwner, conn net.Conn, lookup func(int64) (string, bool), prepare func(*directionPair, DirectionClaims, uint64) error) (*directionPair, DirectionClaims, *directionGate, error) {
	return acceptOwnedDirectionLocked(ctx, owner, conn, lookup, prepare, nil)
}
