package channel

import (
	"io"
	"net/http"

	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/wire"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/nodeapi/framing"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// enrollBodyLimit 是接入请求体上限（令牌 + CSR + 主机信息，远小于它）。
const enrollBodyLimit = 64 << 10

// httpEnroll 是 HTTPS 接入：请求体一帧 EnrollRequest，响应体一帧 EnrollResponse 或状态帧。不要求客户端证书。
func (s *Server) httpEnroll(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req nodev1.EnrollRequest
	if err := framing.Read(io.LimitReader(r.Body, enrollBodyLimit), &req); err != nil {
		writeStatus(w, http.StatusBadRequest, wire.Errorf(wire.CodeInvalidArgument, "接入请求不合法"))
		return
	}
	res, err := s.enr.Do(ctx, &req, remoteIP(r), false)
	if err != nil {
		e := wire.AsError(err)
		writeStatus(w, httpStatusOf(e.Code), e)
		return
	}
	w.Header().Set("Content-Type", contentFrames)
	if err := framing.WriteMessage(w, res); err != nil {
		plog.From(ctx).Info("HTTPS 接入写响应失败", zap.Error(err))
	}
}

// writeStatus 以 HTTP 状态码加一帧状态写出结束原因：节点按帧里的状态码处理，HTTP 状态只给中间设备与排障看。
func writeStatus(w http.ResponseWriter, httpStatus int, e *wire.Error) {
	w.Header().Set("Content-Type", contentFrames)
	if e.Code == wire.CodeReenroll {
		w.Header().Set("X-Pandora-Reenroll", "required")
	}
	w.WriteHeader(httpStatus)
	_ = framing.WriteStatus(w, e.Code, e.Msg)
}

// httpStatusOf 把结束原因译成 HTTP 状态码。
func httpStatusOf(c wire.Code) int {
	switch c {
	case wire.CodeUnauthenticated:
		return http.StatusUnauthorized
	case wire.CodeReenroll, wire.CodeEnrollDenied:
		return http.StatusForbidden
	case wire.CodeUnavailable:
		return http.StatusServiceUnavailable
	case wire.CodeInvalidArgument:
		return http.StatusBadRequest
	case wire.CodeDeadline:
		return http.StatusRequestTimeout
	case wire.CodeSuperseded:
		return http.StatusConflict
	case wire.CodeOverflow, wire.CodeRateLimited:
		return http.StatusTooManyRequests
	case wire.CodeInternal:
		return http.StatusInternalServerError
	default:
		return http.StatusGone
	}
}
