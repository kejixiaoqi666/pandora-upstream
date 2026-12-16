// Package errs 是对外错误的唯一定义：封闭的错误码表、HTTP 状态和中性文案。
//
// 对外只给码和中文文案，内部原因只进日志。前端 core/api.ts 的 SERVER_ERROR_CODES
// 与 specs 的键由 TestServerErrorCodesMatchFrontend 对齐，新增码两处同改。
package errs

import (
	"context"
	"errors"
	"net/http"
	"os"
)

// Code 是对外错误码。
type Code string

const (
	BadRequest   Code = "bad_request"
	Unauthorized Code = "unauthorized"
	Forbidden    Code = "forbidden"
	// CaptchaRequired 是防御中心要求这个来源先过人机验证（网站入口命中异常规则时）；前端弹出验证，通过后重放原请求。
	CaptchaRequired  Code = "captcha_required"
	NotFound         Code = "not_found"
	Conflict         Code = "conflict"
	IdempotencyReuse Code = "idempotency_key_reuse"
	QuoteChanged     Code = "quote_changed"
	OrderPending     Code = "order_pending"
	OrderLapsed      Code = "order_lapsed"
	// PaymentInProgress 是同一张单上一次发起支付还在去渠道建单（订单仍可付，稍后重发）。
	PaymentInProgress Code = "payment_in_progress"
	PaymentUnverified Code = "payment_unverified"
	PriceChanged      Code = "price_changed"
	// BelowMethodMinimum 是发起支付时应付低于所选付款方式的最低额（换一种付款方式还能付，不是「被新的发起取代」）。
	BelowMethodMinimum Code = "below_method_minimum"
	// SubscriptionLimitReached 是用户端新开一份时已到每人份数上限（settings 的 purchase.max_subscriptions）。
	SubscriptionLimitReached Code = "subscription_limit_reached"
	ValidationFailed         Code = "validation_failed"
	RateLimited              Code = "rate_limited"
	Internal                 Code = "internal_error"
	Unavailable              Code = "service_unavailable"
	// MethodNotAllowed 是路由存在但方法不对（405，引擎的 NoMethod）。
	MethodNotAllowed Code = "method_not_allowed"
	// PayloadTooLarge 是 JSON 请求体超过 httpx.MaxBodyBytes 或幂等中间件的上限（413）。
	PayloadTooLarge Code = "payload_too_large"
	// Timeout 是请求 ctx 到期（httpx.Timeout）后 handler 报错（504，由 httpx.Errors 改写）。
	Timeout Code = "timeout"
)

type spec struct {
	status  int
	message string
	// retryable：原样再发一次有可能成功（限流、暂时不可用、超时、上一次还在处理），对外信封的 retryable 取它。
	// 参数错、冲突、权限这类要先改请求或刷新数据，不算。
	retryable bool
}

var specs = map[Code]spec{
	BadRequest:               {http.StatusBadRequest, "请求格式不正确", false},
	Unauthorized:             {http.StatusUnauthorized, "凭据无效或已过期", false},
	Forbidden:                {http.StatusForbidden, "没有权限执行此操作", false},
	CaptchaRequired:          {http.StatusForbidden, "请先完成人机验证", false},
	NotFound:                 {http.StatusNotFound, "资源不存在或无权访问", false},
	Conflict:                 {http.StatusConflict, "数据已被修改，请刷新后重试", false},
	IdempotencyReuse:         {http.StatusConflict, "同一个幂等键不能用于不同的请求", false},
	QuoteChanged:             {http.StatusConflict, "价格已更新，请重新确认", false},
	OrderPending:             {http.StatusConflict, "已有一张待支付的订单", false},
	OrderLapsed:              {http.StatusConflict, "订单已过付款期限", false},
	PaymentInProgress:        {http.StatusConflict, "支付正在发起，请稍候", true},
	PaymentUnverified:        {http.StatusConflict, "还不能确认上一笔付款状态，请先查单，不要重复付款", false},
	PriceChanged:             {http.StatusConflict, "付款金额已变化，请重新选择付款方式并确认金额", false},
	BelowMethodMinimum:       {http.StatusConflict, "支付金额低于这个付款方式的最低额，请换一种付款方式", false},
	SubscriptionLimitReached: {http.StatusConflict, "套餐份数已到上限", false},
	ValidationFailed:         {http.StatusUnprocessableEntity, "请求参数校验未通过", false},
	RateLimited:              {http.StatusTooManyRequests, "操作太频繁，请稍后再试", true},
	Internal:                 {http.StatusInternalServerError, "服务暂时不可用，请稍后重试", true},
	Unavailable:              {http.StatusServiceUnavailable, "服务暂时不可用，请稍后重试", true},
	MethodNotAllowed:         {http.StatusMethodNotAllowed, "请求方法不被允许", false},
	PayloadTooLarge:          {http.StatusRequestEntityTooLarge, "请求内容过大", false},
	Timeout:                  {http.StatusGatewayTimeout, "请求超时，请稍后再试", true},
}

// Error 同时承载对外信息与只进日志的内部原因。
type Error struct {
	Code    Code
	Message string
	// Fields 是字段级校验错误，键为 JSON 字段名。
	Fields map[string]string
	// RetryAfterSeconds 大于 0 时，响应带 Retry-After 头。
	RetryAfterSeconds int
	cause             error
}

func (e *Error) Error() string {
	if e.cause != nil {
		return string(e.Code) + ": " + e.cause.Error()
	}
	return string(e.Code) + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.cause }

// Status 返回该错误对应的 HTTP 状态码；未登记的码按 500 处理。
func (e *Error) Status() int {
	if s, ok := specs[e.Code]; ok {
		return s.status
	}
	return http.StatusInternalServerError
}

// Retryable 报告原样重发是否可能成功（按码表；未登记的码按 internal_error 算可重试）。
// 只是给调用方的提示：写请求要带同一个幂等键重发才安全，前端的重试仍只在 core/api.ts 一处做。
func (e *Error) Retryable() bool {
	if s, ok := specs[e.Code]; ok {
		return s.retryable
	}
	return specs[Internal].retryable
}

// New 用缺省文案构造错误。
func New(code Code) *Error {
	return &Error{Code: code, Message: specs[code].message}
}

// Newf 用自定义文案构造错误；文案会返回给调用方，必须中性、不含内部结构。
func Newf(code Code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// Wrap 构造带内部原因的错误；原因只进日志。
func Wrap(code Code, cause error) *Error {
	return &Error{Code: code, Message: specs[code].message, cause: cause}
}

// Invalid 构造字段校验错误（422）。
func Invalid(fields map[string]string) *Error {
	return &Error{Code: ValidationFailed, Message: specs[ValidationFailed].message, Fields: fields}
}

// IsCanceled 仅在请求操作上下文已取消且错误链明确是取消的结果时返回 true：错误链含 context.Canceled，
// 或含 os.ErrDeadlineExceeded（I/O 期限到了）。后一种是 pgx 在取消落在写阶段时的真实形状：
// 它把连接期限设成过去来打断阻塞的写，pgconn 在这条路径上没换成 context.Canceled，
// 留下 `write failed: … i/o timeout`（`TestRealDriverCancelDuringWrite` 复现）。只在 ctx 已取消时认它；
// ctx 没取消、或只是到期（DeadlineExceeded）时的 I/O 超时、以及别的独立依赖错误都不是客户端取消，不能吞掉。
func IsCanceled(ctx context.Context, err error) bool {
	if ctx == nil || !errors.Is(ctx.Err(), context.Canceled) {
		return false
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, os.ErrDeadlineExceeded)
}

// As 把任意错误转成对外错误；不是 *Error 的一律当作 internal_error，原因保留在 cause 里。
func As(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return Wrap(Internal, err)
}
