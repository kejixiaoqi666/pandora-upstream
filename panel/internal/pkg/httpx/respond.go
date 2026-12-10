package httpx

import (
	"net/http"
	"strconv"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/gin-gonic/gin"
)

// errCodeKey 是 writeError 记下错误码的 gin 上下文键。
const errCodeKey = "pandora.err_code"

// errorBody 是对外错误信封。
type errorBody struct {
	Error errorEnvelope `json:"error"`
}

// errorEnvelope 的形状只增不改（前端 core/api.ts 的 envelopeSchema 同步）：
// retryable 恒有，表示原样重发可能成功；retry_after 是建议等待的秒数，与 Retry-After 头同值，没有就不带。
type errorEnvelope struct {
	Code       errs.Code         `json:"code"`
	Message    string            `json:"message"`
	Fields     map[string]string `json:"fields,omitempty"`
	RequestID  string            `json:"request_id,omitempty"`
	Retryable  bool              `json:"retryable"`
	RetryAfter int               `json:"retry_after,omitempty"`
}

func writeError(c *gin.Context, e *errs.Error) {
	if e == nil {
		e = errs.New(errs.Internal)
	}
	// 访问日志按它给业务拒绝归类（AccessLog 只取 4xx 的）
	c.Set(errCodeKey, string(e.Code))
	id := reqid.From(c.Request.Context())
	body := errorBody{
		Error: errorEnvelope{
			Code:      e.Code,
			Message:   e.Message,
			Fields:    e.Fields,
			Retryable: e.Retryable(),
		},
	}
	if id != "" {
		body.Error.RequestID = id
	}
	if e.RetryAfterSeconds > 0 {
		c.Header("Retry-After", strconv.Itoa(e.RetryAfterSeconds))
		body.Error.RetryAfter = e.RetryAfterSeconds
	}
	c.Header("Content-Type", "application/json; charset=utf-8")
	c.JSON(e.Status(), body)
}

// Fail 把错误记入上下文并中止后续处理器；响应由 Errors 中间件统一写出。
func Fail(c *gin.Context, err error) {
	_ = c.Error(err)
	c.Abort()
}

// OK 返回 200 JSON。
func OK(c *gin.Context, v any) {
	c.JSON(http.StatusOK, v)
}

// Created 返回 201 JSON。
func Created(c *gin.Context, v any) {
	c.JSON(http.StatusCreated, v)
}

// Accepted 返回 202 JSON：请求已登记、由后台任务完成（如批量建用户、签发证书）。
func Accepted(c *gin.Context, v any) {
	c.JSON(http.StatusAccepted, v)
}

// NoContent 返回 204。
func NoContent(c *gin.Context) {
	c.Status(http.StatusNoContent)
}

// NoRoute 处理未匹配路由。
func NoRoute(c *gin.Context) {
	Fail(c, errs.New(errs.NotFound))
}

// NoMethod 处理路由存在但方法不对的请求（引擎要开 HandleMethodNotAllowed）：回 405 信封。
// gin 调用前已写好 Allow 头，这里不动它。
func NoMethod(c *gin.Context) {
	Fail(c, errs.New(errs.MethodNotAllowed))
}
