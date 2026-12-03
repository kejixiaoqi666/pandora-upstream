package wire

import (
	"fmt"

	"github.com/aegispanel/nodeapi/framing"
)

// Code 是会话驱动与接入核心给传输层的结束原因，与传输无关；gRPC 译成 status code（加 reenroll trailer），
// WebSocket 与 HTTPS 原样写进结束状态帧（framing.WriteStatus）。编号与 framing.Code 同一套，只增不改。
type Code = framing.Code

// 结束原因（见 framing 包里各码的含义）。
const (
	CodeUnauthenticated = framing.CodeUnauthenticated
	CodeReenroll        = framing.CodeReenroll
	CodeUnavailable     = framing.CodeUnavailable
	CodeInvalidArgument = framing.CodeInvalidArgument
	CodeDeadline        = framing.CodeDeadline
	CodeSuperseded      = framing.CodeSuperseded
	CodeOverflow        = framing.CodeOverflow
	CodeCanceled        = framing.CodeCanceled
	CodeInternal        = framing.CodeInternal
	CodeRateLimited     = framing.CodeRateLimited
	CodeEnrollDenied    = framing.CodeEnrollDenied
)

// Error 是带结束原因的错误。
type Error struct {
	Code Code
	Msg  string
	// Cause 是底层错误（可空），只进日志。
	Cause error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Msg, e.Cause)
	}
	return e.Msg
}

func (e *Error) Unwrap() error { return e.Cause }

// Errorf 构造一条 Error。
func Errorf(code Code, msg string) *Error { return &Error{Code: code, Msg: msg} }

// AsError 把任意错误规整成 *Error：已是的原样返回，别的包成 CodeCanceled（底层断开一类）。
func AsError(err error) *Error {
	if e, ok := err.(*Error); ok {
		return e
	}
	return &Error{Code: CodeCanceled, Msg: "会话已结束", Cause: err}
}
