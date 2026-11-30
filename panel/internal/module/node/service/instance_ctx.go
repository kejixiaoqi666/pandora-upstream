package service

import (
	"context"

	"github.com/google/uuid"
)

type instanceCtxKey struct{}

// withInstance 把这条流所属机器（实例）的 id 放进 ctx：会话层调数据面的 Record* 时带上，
// 数据面据此把自报信息与心跳同时记到这台机器名下（SessionBackend 的方法签名只有服务器 id，不为此改接口）。
func withInstance(ctx context.Context, instanceID uuid.UUID) context.Context {
	return context.WithValue(ctx, instanceCtxKey{}, instanceID)
}

// instanceFrom 取 ctx 里的实例 id；没有（老路径、测试里直接调数据面）返回 false。
func instanceFrom(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(instanceCtxKey{}).(uuid.UUID)
	return id, ok && id != uuid.Nil
}
