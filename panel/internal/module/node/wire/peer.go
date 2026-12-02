// Package wire 是节点通道里与传输方式无关的那一层：proto 与 service 类型互转、会话驱动（收 Hello、
// 登记会话、收发分发）、接入核心，以及鉴权结果在 ctx 里的放取。gRPC、WebSocket、HTTPS 三个传输层
// 都调它，各自只做握手、鉴权取证书与错误码翻译。不碰数据库（depguard 钉住），业务都经 node service。
package wire

import (
	"context"
	"math/big"

	"github.com/google/uuid"
)

type (
	serverIDKey   struct{}
	certSerialKey struct{}
	instanceIDKey struct{}
)

// WithInstanceID 把证书属于哪台机器（实例）放进 ctx（只由鉴权拦截器调用）。
func WithInstanceID(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, instanceIDKey{}, id)
}

// InstanceIDFrom 取鉴权拦截器放进 ctx 的实例 id；没有返回 false。
func InstanceIDFrom(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(instanceIDKey{}).(uuid.UUID)
	return id, ok
}

// WithServerID 把经客户端证书认证过的服务器 id 放进 ctx（只由鉴权拦截器调用）。
func WithServerID(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, serverIDKey{}, id)
}

// ServerIDFrom 取鉴权拦截器放进 ctx 的服务器 id；没有（未经拦截器）返回 false。
func ServerIDFrom(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(serverIDKey{}).(uuid.UUID)
	return id, ok
}

// WithCertSerial 把建流时出示的客户端证书序列号放进 ctx（只由鉴权拦截器调用）。
// 续期要求它仍是这台服务器 active 那份的序列号，登记后复核身份也用它。
func WithCertSerial(ctx context.Context, serial *big.Int) context.Context {
	return context.WithValue(ctx, certSerialKey{}, new(big.Int).Set(serial))
}

// CertSerialFrom 取鉴权拦截器放进 ctx 的客户端证书序列号；没有返回 false。
func CertSerialFrom(ctx context.Context) (*big.Int, bool) {
	v, ok := ctx.Value(certSerialKey{}).(*big.Int)
	if !ok {
		return nil, false
	}
	return new(big.Int).Set(v), true
}
