package grpc

import (
	"context"
	"net"
	"strings"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/grpc/peer"

	"github.com/aegispanel/aegis/internal/module/node/wire"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
)

type enrollServer struct {
	nodev1.UnimplementedEnrollmentServiceServer
	core *wire.Enroll
}

func newEnrollServer(svc wire.Enroller, limiter *ratelimit.Limiter, perMinute int) *enrollServer {
	return &enrollServer{core: wire.NewEnroll(svc, limiter, perMinute)}
}

// Enroll 用一次性令牌与 CSR 换客户端证书；错误一律回中性的状态码，不区分令牌不存在与已用。
func (e *enrollServer) Enroll(ctx context.Context, req *nodev1.EnrollRequest) (*nodev1.EnrollResponse, error) {
	res, err := e.core.Do(ctx, req, peerIP(ctx), false)
	if err != nil {
		return nil, statusOf(err)
	}
	return res, nil
}

// peerIP 取对端 IP（取不到时用对端地址原文，再取不到用 "unknown"）。
func peerIP(ctx context.Context) string {
	p, ok := peer.FromContext(ctx)
	if !ok || p == nil || p.Addr == nil {
		return "unknown"
	}
	addr := p.Addr.String()
	if addr == "" {
		return "unknown"
	}
	if host, _, err := net.SplitHostPort(addr); err == nil && host != "" {
		return host
	}
	if ip := net.ParseIP(strings.TrimSpace(addr)); ip != nil {
		return ip.String()
	}
	return addr
}
