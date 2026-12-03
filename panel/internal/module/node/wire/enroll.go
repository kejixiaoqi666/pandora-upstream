package wire

import (
	"context"
	"errors"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
)

// Enroller 是接入要的 service 方法（*service.Service 实现）。
type Enroller interface {
	Enroll(ctx context.Context, in service.EnrollInput) (service.EnrollResult, error)
}

const enrollRateRule = "node_enroll_ip"

// Enroll 是与传输无关的接入核心：按来源 IP 限流、proto 互转、把 service 的错误译成结束原因。
// gRPC 与 HTTPS 两条接入路径都调它，共用同一个限流规则（同一个来源在两条路径上的次数合计）。
type Enroll struct {
	svc     Enroller
	limiter *ratelimit.Limiter
	rule    ratelimit.Rule
}

// NewEnroll 构造接入核心；limiter 为 nil 时不限流（只给测试用），perMinute ≤ 0 用 10。
func NewEnroll(svc Enroller, limiter *ratelimit.Limiter, perMinute int) *Enroll {
	if perMinute <= 0 {
		perMinute = 10
	}
	return &Enroll{
		svc:     svc,
		limiter: limiter,
		rule:    ratelimit.PerMinute(enrollRateRule, perMinute).StrictMode(),
	}
}

// Do 用一次性令牌与 CSR 换客户端证书；错误一律回中性的结束原因，不区分令牌不存在与已用。
// remoteIP 是对端 IP（取不到传 "unknown"），用于限流与审计；viaProxy 为真表示对端可能是 CDN 边缘（WebSocket 接入），
// 这时不拿它回填服务器的地区与公网地址（见 service.EnrollInput.ViaProxy）。
func (e *Enroll) Do(ctx context.Context, req *nodev1.EnrollRequest, remoteIP string, viaProxy bool) (*nodev1.EnrollResponse, error) {
	if e.limiter != nil {
		if err := e.limiter.Allow(ctx, e.rule, remoteIP); err != nil {
			var ee *errs.Error
			if errors.As(err, &ee) && ee.Code == errs.RateLimited {
				return nil, Errorf(CodeRateLimited, "接入请求太频繁，稍后再试")
			}
			return nil, Errorf(CodeUnavailable, "暂时无法处理接入")
		}
	}

	in := service.EnrollInput{
		Token:        req.GetToken(),
		CSRDER:       req.GetCsrDer(),
		RequestID:    req.GetRequestId(),
		AgentVersion: req.GetAgentVersion(),
		RemoteIP:     remoteIP,
		ViaProxy:     viaProxy,
	}
	if h := req.GetHost(); h != nil {
		in.Host = service.EnrollHostInfo{
			Hostname:    h.GetHostname(),
			OS:          h.GetOs(),
			Arch:        h.GetArch(),
			CPUCores:    h.GetCpuCores(),
			MemoryBytes: h.GetMemoryBytes(),
			DiskBytes:   h.GetDiskBytes(),
		}
	}

	res, err := e.svc.Enroll(ctx, in)
	if err != nil {
		if errors.Is(err, service.ErrEnrollInvalid) {
			return nil, Errorf(CodeInvalidArgument, "接入请求不合法")
		}
		if errors.Is(err, service.ErrEnrollDenied) {
			return nil, Errorf(CodeEnrollDenied, "接入被拒绝：令牌无效、已用或已过期")
		}
		var ee *errs.Error
		if errors.As(err, &ee) && ee.Code == errs.Unavailable {
			return nil, Errorf(CodeUnavailable, "面板暂时无法接入节点")
		}
		plog.From(ctx).Error("节点接入失败", zap.Error(err))
		return nil, Errorf(CodeInternal, "internal error")
	}

	return &nodev1.EnrollResponse{
		ServerId:     res.ServerID.String(),
		CertChainPem: res.ChainPEM,
		CaBundlePem:  res.CAPEM,
	}, nil
}
