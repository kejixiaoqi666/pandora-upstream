package outbound

import "context"

// 连接关闭钩子（批 2a 连接数上限）：数据面在拨号前占一个名额，把「还名额」挂在 ctx 上，
// Set.DialTCP / ListenUDP 拨号成功时并进租约，连接关掉时随租约一起调。
// 不包一层连接，转发照旧认得出租约下面的裸 TCP / UDP（splice、批量收发不受影响）。
// 拨号失败时钩子不调，由放钩子的一方自己还。钩子须可重复调用（调用方自己做一次性）。

type closeHookKey struct{}

// WithCloseHook 返回带关闭钩子的 ctx；fn 为 nil 时原样返回。
func WithCloseHook(ctx context.Context, fn func()) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, closeHookKey{}, fn)
}

// withCloseHook 把 ctx 上的钩子接在 release 后面。
func withCloseHook(ctx context.Context, release func()) func() {
	hook, _ := ctx.Value(closeHookKey{}).(func())
	if hook == nil {
		return release
	}
	return func() {
		release()
		hook()
	}
}
