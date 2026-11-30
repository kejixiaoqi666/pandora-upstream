package grpc

// ControlService 的 gRPC 适配：取 metadata 里的 x-request-id、把流交给与传输无关的驱动（wire.Driver），
// 再把结束原因译成 gRPC 状态码；身份失效（CodeReenroll）时附带 TrailerReenroll。

import (
	"context"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/module/node/wire"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
)

type controlServer struct {
	nodev1.UnimplementedControlServiceServer
	drv *wire.Driver
}

// NewControlServer 构造 ControlService 的服务端实现；server.go 注册它。会话管理器每次建流时经
// svc.SessionManager() 取（装配时 svc.UseSessions(svc.NewSessions(...))），没装配时建流回 Unavailable。
func NewControlServer(svc *service.Service) nodev1.ControlServiceServer {
	return &controlServer{drv: wire.NewDriver(svc)}
}

// Session 处理一条控制流：鉴权结果已由拦截器放进 ctx，这里只补 req_id、跑驱动、翻译结束原因。
func (c *controlServer) Session(stream nodev1.ControlService_SessionServer) error {
	ctx := wire.WithStreamLogger(stream.Context(), incomingRequestID(stream.Context()))
	err := c.drv.Run(ctx, stream, nodev1.Transport_TRANSPORT_GRPC)
	st := statusOf(err)
	if status.Code(st) == codes.PermissionDenied {
		stream.SetTrailer(metadata.Pairs(TrailerReenroll, "required"))
	}
	return st
}

// incomingRequestID 读 metadata 里的 x-request-id（没有为空）。
func incomingRequestID(ctx context.Context) string {
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if v := md.Get(reqid.MetadataKey); len(v) > 0 {
			return v[0]
		}
	}
	return ""
}

// statusOf 把驱动的结束原因译成 gRPC 状态。
func statusOf(err error) error {
	if err == nil {
		return nil
	}
	e, ok := err.(*wire.Error)
	if !ok {
		return status.Error(codes.Unknown, err.Error())
	}
	switch e.Code {
	case wire.CodeUnauthenticated:
		return status.Error(codes.Unauthenticated, e.Msg)
	case wire.CodeReenroll, wire.CodeEnrollDenied:
		return status.Error(codes.PermissionDenied, e.Msg)
	case wire.CodeUnavailable:
		return status.Error(codes.Unavailable, e.Msg)
	case wire.CodeInvalidArgument:
		return status.Error(codes.InvalidArgument, e.Msg)
	case wire.CodeDeadline:
		return status.Error(codes.DeadlineExceeded, e.Msg)
	case wire.CodeSuperseded:
		return status.Error(codes.Aborted, e.Msg)
	case wire.CodeOverflow, wire.CodeRateLimited:
		return status.Error(codes.ResourceExhausted, e.Msg)
	case wire.CodeInternal:
		return status.Error(codes.Internal, e.Msg)
	default:
		if e.Cause != nil {
			// 节点断开、流结束这类底层错误原样交回 gRPC（状态码由它判）
			return e.Cause
		}
		return status.Error(codes.Canceled, e.Msg)
	}
}
