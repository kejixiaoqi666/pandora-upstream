// Package httpx 是新栈的 gin 中间件、统一错误响应与请求绑定。不碰数据库。
package httpx

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/aegispanel/aegis/internal/pkg/reqstats"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// 访问日志里 request_end 的取值（低基数）。
const (
	requestEndCompleted = "completed"
	requestEndCanceled  = "canceled"
	requestEndDeadline  = "deadline"
)

// statusClientClosed 是访问日志里「客户端已断开、5xx 没送到」的状态码（沿用 nginx 的 499）。
const statusClientClosed = 499

// requestEnd 判断请求怎么结束的。incoming 是 Timeout 包装之前的请求 ctx，final 是处理结束后 c.Request 上的 ctx。
// Timeout 返回时总会 cancel 自己的子 ctx，所以 final 只用来认「期限先到」（到期后再 cancel，Err 仍是 DeadlineExceeded）；
// 客户端取消只看 incoming，不能拿已被 defer cancel 的子 ctx 猜。
func requestEnd(incoming, final context.Context) string {
	switch {
	case errors.Is(final.Err(), context.DeadlineExceeded):
		return requestEndDeadline
	case errors.Is(incoming.Err(), context.Canceled):
		return requestEndCanceled
	default:
		return requestEndCompleted
	}
}

// RequestID 规范化 X-Request-ID，回写响应头，把带 req_id 字段的 logger 与来源信息（IP、UA）放进请求 ctx，
// 并放一个每请求计数器（reqstats），供访问日志与指标读取。
func RequestID(base *zap.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		// HTTP、审计与离线网关统一用小写 UUID；不改变任务与 gRPC 的编号契约。
		id := strings.ToLower(reqid.Normalize(c.GetHeader(reqid.Header)))
		c.Header(reqid.Header, id)
		ctx := plog.WithReqID(c.Request.Context(), base, id)
		ctx = reqmeta.With(ctx, reqmeta.Meta{IP: c.ClientIP(), UserAgent: c.Request.UserAgent(), RequestID: id})
		ctx = reqstats.With(ctx, reqstats.New())
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// route 返回路由模板；未匹配时为 "-"。日志里只写模板，绝不写原始路径（路径段里可能有令牌）。
func route(c *gin.Context) string {
	if p := c.FullPath(); p != "" {
		return p
	}
	return "-"
}

// AccessLog 每个请求写一行 access 日志。SQL 条数与耗时、Redis 命令数（pipeline 按命令数）写入 sql_n/sql_ms/redis_n；没有计数器时为 0。
func AccessLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		incoming := c.Request.Context()
		c.Next()
		status := c.Writer.Status()
		st := reqstats.From(c.Request.Context())
		end := requestEnd(incoming, c.Request.Context())
		// 客户端已断开时写出的 5xx 没人收到：status 记 499（nginx 的「客户端关闭请求」），按 5xx 统计与告警时不算它；
		// 实际写出的码留在 resp_status 备查。只改日志，不改响应。
		logged := status
		if status >= 500 && end == requestEndCanceled {
			logged = statusClientClosed
		}
		fields := []zap.Field{
			zap.String("method", c.Request.Method),
			zap.String("route", route(c)),
			zap.Int("status", logged),
			zap.String("request_end", end),
			zap.Float64("dur_ms", float64(time.Since(start).Microseconds())/1000),
			zap.Int("bytes", c.Writer.Size()),
			zap.Int64("sql_n", st.SQLCount()),
			zap.Float64("sql_ms", float64(st.SQLDuration().Microseconds())/1000),
			zap.Int64("redis_n", st.RedisCount()),
		}
		if logged != status {
			fields = append(fields, zap.Int("resp_status", status))
		}
		// 业务拒绝（4xx）带上错误码：每小时报错分组按「路由 + 码」看哪类拒绝新冒出来或变多（prod-ops「用户碰壁」）。
		// 5xx 不加：它们另有 request failed 一行，归类键不跟着变。
		if code := c.GetString(errCodeKey); code != "" && status >= 400 && status < 500 {
			fields = append(fields, zap.String("code", code))
		}
		// 带对了运维令牌的（OpsMark：升级探测、验收脚本）记 ops：报错分组与 check.sh 的接口统计据它跳过我们自己的请求
		if reqmeta.From(c.Request.Context()).Ops {
			fields = append(fields, zap.Bool("ops", true))
		}
		l := plog.From(c.Request.Context())
		// 客户端已断开的 5xx 没有人收到，不是服务故障；真故障由 Errors 另记一条 request failed（独立错误仍是 ERROR），
		// 这里降成 Info，保留一行供按 request_end 统计。
		if status >= 500 && end != requestEndCanceled {
			l.Error("access", fields...)
			return
		}
		l.Info("access", fields...)
	}
}

// Recovery 捕获 panic，记日志并回 500 信封；连接已断时只记日志。
func Recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			l := plog.From(c.Request.Context())
			if err, ok := rec.(error); ok && brokenPipe(err) {
				l.Warn("client gone", zap.String("route", route(c)), zap.Error(err))
				c.Abort()
				return
			}
			l.Error("panic", zap.String("route", route(c)), zap.Any("panic", rec), zap.Stack("stack"))
			if !c.Writer.Written() {
				writeError(c, errs.New(errs.Internal))
			}
			c.Abort()
		}()
		c.Next()
	}
}

func brokenPipe(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) {
		var se *os.SyscallError
		if errors.As(op.Err, &se) {
			return errors.Is(se.Err, syscall.EPIPE) || errors.Is(se.Err, syscall.ECONNRESET)
		}
	}
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

// hstsValue 是生产下的 HSTS：一年；不带 includeSubDomains（站长的其他子域是否全走 https 不归面板管），不带 preload。
const hstsValue = "max-age=31536000"

// permissionsPolicy 关掉面板用不到的浏览器能力（剪贴板不在内：用户端要复制订阅链接）。
const permissionsPolicy = "camera=(), microphone=(), geolocation=(), usb=(), payment=()"

// robotsNoIndex 用于 /v1 API：接口响应不该被搜索引擎收录；入口页与静态资源不加，由入口页的 meta robots 与 robots.txt 管。
const robotsNoIndex = "noindex, nofollow"

// SecurityHeaders 写通用安全响应头。hsts 只在生产为 true：生产强制 https（public_base_url 校验），
// 本机开发走 http，带上 HSTS 会让浏览器把 localhost 记成只许 https。
// HSTS 放在这里而不是 nginx：nginx 里某个 location 一旦写了自己的 add_header，就不再继承 server 级的。
func SecurityHeaders(hsts bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", permissionsPolicy)
		h.Set("Cache-Control", "no-store")
		if hsts {
			h.Set("Strict-Transport-Security", hstsValue)
		}
		path := c.Request.URL.Path
		if path == "/v1" || strings.HasPrefix(path, "/v1/") {
			h.Set("X-Robots-Tag", robotsNoIndex)
		}
		c.Next()
	}
}

// Timeout 给请求 ctx 设期限；exempt 返回 true 的请求（如 SSE）不设。到期后 handler 报的 DeadlineExceeded 由 Errors 映射成 504 timeout。
func Timeout(d time.Duration, exempt func(*gin.Context) bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if exempt != nil && exempt(c) {
			c.Next()
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), d)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// Concurrency 限制同时处理的请求数，满了立即回 503，不排队。
// exempt 返回 true 的请求不占名额（如 SSE 长连接）。
func Concurrency(n int, exempt func(*gin.Context) bool) gin.HandlerFunc {
	sem := make(chan struct{}, n)
	return func(c *gin.Context) {
		if exempt != nil && exempt(c) {
			c.Next()
			return
		}
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
			c.Next()
		default:
			writeError(c, errs.New(errs.Unavailable))
			c.Abort()
		}
	}
}

// Errors 把处理器经 Fail 记下的错误统一写成信封；5xx 记 Error 日志，原因只进日志。
func Errors() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Errors 排在 Timeout 外面，这里取到的是 Timeout 包装之前的请求 ctx：客户端取消只看它，
		// 不看处理结束后 c.Request 上已被 Timeout defer cancel 的子 ctx。
		incoming := c.Request.Context()
		c.Next()
		if len(c.Errors) == 0 || c.Writer.Written() {
			return
		}
		raw := c.Errors.Last().Err
		e := errs.As(raw)
		// 请求 ctx 已到期（Timeout 设的期限）且错误链里有 DeadlineExceeded：回 504 timeout，而不是 500。
		// 只看请求 ctx 自己到期：handler 内部另设的短期限（如 readyz 的 2 秒 ping）到期不算请求超时。
		if e.Status() >= 500 && errors.Is(raw, context.DeadlineExceeded) &&
			errors.Is(c.Request.Context().Err(), context.DeadlineExceeded) {
			e = errs.Wrap(errs.Timeout, raw)
		}
		l := plog.From(c.Request.Context())
		if errs.IsCanceled(incoming, raw) {
			l.Debug("request canceled", zap.String("route", route(c)), zap.String("code", string(e.Code)), zap.Error(raw))
		} else if e.Status() >= 500 {
			l.Error("request failed", zap.String("route", route(c)), zap.String("code", string(e.Code)), zap.Error(raw))
		} else {
			l.Debug("request rejected", zap.String("route", route(c)), zap.String("code", string(e.Code)), zap.Error(raw))
		}
		writeError(c, e)
	}
}
