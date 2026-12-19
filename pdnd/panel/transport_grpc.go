package panel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
)

// grpcTransport 是原有的 gRPC 双向流通道。
type grpcTransport struct {
	s *Session
}

func (t *grpcTransport) Kind() Transport { return TransportGRPC }
func (t *grpcTransport) Address() string { return t.s.hostport }

// dialOptions：a 非 nil 时把拨号与 TLS 握手的用时记进去（gRPC 拨号的 ctx 不是流的 ctx，只能这样带）。
func (t *grpcTransport) dialOptions(a *attemptTrace) []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithTransportCredentials(tracedCreds{credentials.NewTLS(t.s.o.Identity.ClientTLSConfig(t.s.host)), a}),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time: keepaliveTime, Timeout: keepaliveTimeout, PermitWithoutStream: true,
		}),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return t.s.dial(context.WithValue(ctx, traceKey{}, a), addr)
		}),
	}
}

// Open 每次新建连接（续期之后的握手因此一定用新证书）。
func (t *grpcTransport) Open(ctx context.Context, requestID string) (wireStream, error) {
	conn, err := grpc.NewClient("passthrough:///"+t.s.hostport, t.dialOptions(traceFrom(ctx))...)
	if err != nil {
		return nil, err
	}
	stream, err := nodev1.NewControlServiceClient(conn).Session(
		metadata.AppendToOutgoingContext(ctx, "x-request-id", requestID))
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &grpcStream{conn: conn, stream: stream}, nil
}

// Probe 建一次连接并等它进入 Ready（TLS 握手完成），不开流。
func (t *grpcTransport) Probe(ctx context.Context) error {
	conn, err := grpc.NewClient("passthrough:///"+t.s.hostport, t.dialOptions(nil)...)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.Connect()
	for {
		st := conn.GetState()
		if st == connectivity.Ready {
			return nil
		}
		if st == connectivity.TransientFailure || st == connectivity.Shutdown {
			return fmt.Errorf("gRPC 连接 %s", st)
		}
		if !conn.WaitForStateChange(ctx, st) {
			return ctx.Err()
		}
	}
}

// grpcSessionStream 是 grpcStream 用到的那一小块客户端流（便于用假流测试）。
type grpcSessionStream interface {
	Send(*nodev1.SessionRequest) error
	Recv() (*nodev1.SessionResponse, error)
	Trailer() metadata.MD
}

type grpcStream struct {
	conn   *grpc.ClientConn
	stream grpcSessionStream
}

func (g *grpcStream) Send(m *nodev1.SessionRequest) error { return g.stream.Send(m) }

// Recv 出错后 trailer 已就位：身份失效的结束（PermissionDenied + 重新接入 trailer）翻成 errReenrollRequired。
func (g *grpcStream) Recv() (*nodev1.SessionResponse, error) {
	m, err := g.stream.Recv()
	if err != nil && reenrollRequired(err, g.stream.Trailer()) {
		return nil, fmt.Errorf("%w: %v", errReenrollRequired, err)
	}
	return m, err
}

func (g *grpcStream) Close() error {
	if g.conn == nil {
		return nil
	}
	return g.conn.Close()
}

// helloSendError 把发 Hello 的错误换成真实原因：Send 返回 io.EOF 说明服务端已经结束流，
// 真实状态要再 Recv 一次才拿得到（三种通道同理：gRPC 看 trailer，帧通道读状态帧）。
// 前提：面板在收到 Hello 之前不会往流里发消息，所以这一次 Recv 拿到的只能是流结束的原因，不会吞掉业务消息。
func helloSendError(err error, stream interface {
	Recv() (*nodev1.SessionResponse, error)
}) error {
	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("发送 Hello: %w", err)
	}
	_, rerr := stream.Recv()
	if errors.Is(rerr, errReenrollRequired) {
		return rerr
	}
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return fmt.Errorf("发送 Hello: %w", rerr)
	}
	return fmt.Errorf("发送 Hello: %w", err)
}
