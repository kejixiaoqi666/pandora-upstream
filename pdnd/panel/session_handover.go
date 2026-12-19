package panel

// 热升级交接出来的新进程连面板（SessionOptions.HandoverWithin）。交接只等有限的时间：第一次建流卡住
// （TCP 没回、TLS 不动、面板收了 Hello 不回 Welcome）不能把整次升级拖死，所以拿到第一个 Welcome 之前
// 每次建流有上限、失败一次就换下一条通道、只隔 handoverRetryDelay 不走退避。
// 每次建流都记下走到了哪一步、每步用了多久，失败时说清卡在哪（attemptTrace）。

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http/httptrace"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc/credentials"
)

const (
	// handoverAttempts：交接期限按这么多份切给单次建流（含拨号、TLS、发 Hello、等 Welcome），
	// 期限内至少能试满三次：gRPC → WebSocket → HTTPS，没配备用通道就是 gRPC 重试。
	handoverAttempts   = 4
	handoverRetryDelay = 250 * time.Millisecond
)

var errAttemptTimeout = errors.New("单次建流超时")

// attemptTrace 是一次建流的步骤记录：解析、TCP、TLS、发 Hello、等 Welcome 各用了多久，没走完的那一步就是卡住的地方。
type attemptTrace struct {
	kind Transport
	addr string

	mu    sync.Mutex
	start time.Time
	at    time.Time
	stage string
	steps []string
	done  bool      // 拿到了 Welcome
	end   time.Time // 没拿到 Welcome 就结束的时刻；零值表示还在进行
}

func newAttemptTrace(kind Transport, addr string) *attemptTrace {
	now := time.Now()
	return &attemptTrace{kind: kind, addr: addr, start: now, at: now, stage: "建流"}
}

// mark 结束当前一步、开始下一步。nil 或已结束的记录不记。
func (a *attemptTrace) mark(stage string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		return
	}
	now := time.Now()
	a.steps = append(a.steps, fmt.Sprintf("%s %s", a.stage, now.Sub(a.at).Round(time.Millisecond)))
	a.stage, a.at = stage, now
}

// finish 在拿到 Welcome 时调：之后的长轮询请求不再往里记。
func (a *attemptTrace) finish() {
	a.mark("")
	a.mu.Lock()
	a.done = true
	a.mu.Unlock()
}

// stop 在这次建流结束时调：没拿到 Welcome 的，用时定格在这一刻。
func (a *attemptTrace) stop() {
	a.mu.Lock()
	if !a.done && a.end.IsZero() {
		a.end = time.Now()
	}
	a.mu.Unlock()
}

// String 形如「grpc panel:9443：解析 panel:9443 2ms → TCP 203.0.113.1:9443 31ms → TLS 5s（卡在这一步，共 5.03s）」。
func (a *attemptTrace) String() string {
	if a == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	steps := strings.Join(a.steps, " → ")
	if a.done {
		return fmt.Sprintf("%s %s：%s", a.kind, a.addr, steps)
	}
	now, state := a.end, "卡在这一步"
	if now.IsZero() {
		now, state = time.Now(), "进行中"
	}
	if steps != "" {
		steps += " → "
	}
	return fmt.Sprintf("%s %s：%s%s %s（%s，共 %s）", a.kind, a.addr, steps, a.stage,
		now.Sub(a.at).Round(time.Millisecond), state, now.Sub(a.start).Round(time.Millisecond))
}

type traceKey struct{}

// withTrace 把记录挂进 ctx：拨号（dial）从这里取，WebSocket 与 HTTPS 通道的外层 TLS 经 httptrace 记。
func withTrace(ctx context.Context, a *attemptTrace) context.Context {
	ctx = context.WithValue(ctx, traceKey{}, a)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		TLSHandshakeStart: func() { a.mark("TLS") },
		TLSHandshakeDone:  func(tls.ConnectionState, error) { a.mark("HTTP 请求") },
	})
}

func traceFrom(ctx context.Context) *attemptTrace {
	a, _ := ctx.Value(traceKey{}).(*attemptTrace)
	return a
}

// dial 拨 TCP，把「解析」「TCP」两步记进 ctx 里的建流记录；测试注入的 Dialer 只记成一步「拨号」。
func (s *Session) dial(ctx context.Context, addr string) (net.Conn, error) {
	a := traceFrom(ctx)
	if s.o.Dialer != nil {
		a.mark("拨号 " + addr)
		return s.o.Dialer(ctx, addr)
	}
	a.mark("解析 " + addr)
	d := net.Dialer{ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
		a.mark("TCP " + address)
		return nil
	}}
	return d.DialContext(ctx, "tcp", addr)
}

// tracedCreds 给 gRPC 的 TLS 握手计时（gRPC 拨号的 ctx 不带流的 ctx，记录只能这样带进来）。
type tracedCreds struct {
	credentials.TransportCredentials
	a *attemptTrace
}

func (c tracedCreds) ClientHandshake(ctx context.Context, authority string, raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	c.a.mark("TLS")
	conn, info, err := c.TransportCredentials.ClientHandshake(ctx, authority, raw)
	if err == nil {
		c.a.mark("HTTP/2 建流")
	}
	return conn, info, err
}

func (c tracedCreds) Clone() credentials.TransportCredentials {
	return tracedCreds{TransportCredentials: c.TransportCredentials.Clone(), a: c.a}
}

// startAttempt 开始一次建流的记录；交接中还给这次建流设上限（到点以 errAttemptTimeout 取消 sctx），
// 返回的 stop 在拿到 Welcome 时撤掉上限。
func (s *Session) startAttempt(tr transport, cancel context.CancelCauseFunc) (*attemptTrace, func()) {
	a := newAttemptTrace(tr.Kind(), tr.Address())
	if !s.handover {
		return a, func() {}
	}
	s.mu.Lock()
	s.handoverTried = append(s.handoverTried, a)
	s.mu.Unlock()
	limit := s.o.HandoverWithin / handoverAttempts
	t := time.AfterFunc(limit, func() { cancel(fmt.Errorf("%w（%s 内没拿到 Welcome）", errAttemptTimeout, limit)) })
	return a, func() { t.Stop() }
}

// attemptErr：sctx 是被单次建流上限取消的，就报上限，不报底层的 context canceled。
func attemptErr(sctx context.Context, err error) error {
	if cause := context.Cause(sctx); errors.Is(cause, errAttemptTimeout) {
		return cause
	}
	return err
}

// HandoverReport 列出交接中每次建流走到哪一步、各用了多久（最后一条没结束的就是卡住的那次）。
// 交接等不到 Welcome 时由调用方写进日志与升级回报的详情。
func (s *Session) HandoverReport() string {
	s.mu.Lock()
	tried := append([]*attemptTrace(nil), s.handoverTried...)
	s.mu.Unlock()
	if len(tried) == 0 {
		return "还没开始建流"
	}
	parts := make([]string, len(tried))
	for i, a := range tried {
		parts[i] = fmt.Sprintf("第 %d 次 %s", i+1, a)
	}
	return strings.Join(parts, "；")
}
