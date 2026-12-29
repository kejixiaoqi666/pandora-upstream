package handler

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 订阅拉取（GET /:prefix/:token）的 HTTP 外壳：认证、渲染、限流、记日志都在 service.Pull。
//
// 失败路径与「路径不存在」无法区分：前缀或令牌不对、凭据失效、订阅停用、主人停用，以及认证后读库出错，
// 一律回同一个伪装 404（出错的那种在日志里留 ERROR，日志不带令牌、前缀与路径）。
// 唯一的例外是令牌有效、订阅过期：回 200 与一条到期提示节点。超限回 429 纯文本；分发依赖没装配回 503。

// decoyPage 是所有失败请求看到的静态 404 页。
const decoyPage = `<!doctype html>
<html><head><meta charset="utf-8"><title>404 Not Found</title></head>
<body><h1>Not Found</h1><p>The requested URL was not found on this server.</p></body></html>
`

// writeDecoy 回伪装 404：除调用方已设的 X-Robots-Tag 外不加自定义头。
func writeDecoy(c *gin.Context) {
	c.Data(http.StatusNotFound, "text/html; charset=utf-8", []byte(decoyPage))
}

// formatUserinfo 生成 Subscription-Userinfo 头。
func formatUserinfo(u service.Userinfo) string {
	var b strings.Builder
	b.WriteString("upload=" + strconv.FormatInt(u.Upload, 10))
	b.WriteString("; download=" + strconv.FormatInt(u.Download, 10))
	// 不限量（或没有流量额度）不写 total：写 0 会被客户端画成「0B / 0B」。
	if u.Total > 0 {
		b.WriteString("; total=" + strconv.FormatInt(u.Total, 10))
	}
	if u.Expire > 0 {
		b.WriteString("; expire=" + strconv.FormatInt(u.Expire, 10))
	}
	return b.String()
}

// subscribeTarget 读查询参数 target、flag、type 里第一个非空值。
func subscribeTarget(c *gin.Context) string {
	for _, key := range []string{"target", "flag", "type"} {
		if v := strings.TrimSpace(c.Query(key)); v != "" {
			return v
		}
	}
	return ""
}

// subscribe 是公开订阅拉取 GET /:prefix/:token。
func (h *Handler) subscribe(c *gin.Context) {
	// 订阅正文与伪装 404 都不该被收录；所有两段路径都进这里，所以带不带这个头分不出真假路径。
	c.Header("X-Robots-Tag", "noindex, nofollow")
	if h.servesImportPage(c) {
		h.importPage(c)
		return
	}
	ctx := c.Request.Context()
	res, err := h.svc.Pull(ctx, service.PullRequest{
		Host:        c.Request.Host,
		Prefix:      c.Param("prefix"),
		Token:       c.Param("token"),
		Target:      subscribeTarget(c),
		Types:       c.Query("types"),
		Filter:      c.Query("filter"),
		IfNoneMatch: c.GetHeader("If-None-Match"),
		// 专属客户端声明自己能执行的自研协议（docs/protocols/integration.md 第 4 节）
		PandoraTypes: c.GetHeader(render.PandoraCoreTypesHeader),
	})
	if err != nil {
		// 导入窗口关着：令牌是对的，只是不在窗口内，不算猜令牌（不调 noteDenied），对外同样伪装 404
		if errors.Is(err, service.ErrImportClosed) {
			writeDecoy(c)
			return
		}
		if errors.Is(err, service.ErrPullDenied) {
			h.noteDenied(c)
			writeDecoy(c)
			return
		}
		var he *errs.Error
		if errors.As(err, &he) && he.Code == errs.RateLimited {
			sec := he.RetryAfterSeconds
			if sec < 1 {
				sec = 1
			}
			c.Header("Retry-After", strconv.Itoa(sec))
			c.Data(http.StatusTooManyRequests, "text/plain; charset=utf-8", []byte("too many requests\n"))
			return
		}
		// 只有「分发没装配」回 503；认证之后别的 Unavailable（读库、取线路）也回伪装页，否则 503 就成了「令牌有效」的标志
		if errors.Is(err, service.ErrDeliveryUnavailable) {
			httpx.Fail(c, err)
			return
		}
		if errs.IsCanceled(ctx, err) {
			plog.From(ctx).Debug("订阅拉取失败", zap.Error(err))
		} else {
			plog.From(ctx).Error("订阅拉取失败", zap.Error(err))
		}
		writeDecoy(c)
		return
	}
	c.Header("Subscription-Userinfo", formatUserinfo(res.Userinfo))
	c.Header("Profile-Update-Interval", strconv.Itoa(res.UpdateIntervalHours))
	if res.WebPageURL != "" {
		c.Header("Profile-Web-Page-Url", res.WebPageURL)
	}
	// 订阅正文含节点与凭据专属的私有 DoH 地址：只许私有缓存，且每次使用前要回源校验（ETag），不能给共享缓存直接复用。
	c.Header("Cache-Control", "private, no-cache, must-revalidate")
	if res.ContentDisposition != "" {
		c.Header("Content-Disposition", res.ContentDisposition)
	}
	if res.ETag != "" {
		c.Header("ETag", res.ETag)
	}
	if res.NotModified {
		c.Status(http.StatusNotModified)
	} else {
		c.Data(http.StatusOK, res.ContentType, res.Body)
	}
	if delivered, ok := c.Get(pullDeliveredKey{}); ok && len(c.Errors) == 0 {
		delivered.(func())()
	}
}

// dohMaxQuery 是 GET ?dns= 参数的长度上限（base64url，对应 512 字节的报文）。
const dohMaxQuery = 700

// doh 是私有 DoH（GET|POST /:prefix/:token/dns-query）：认证与拉取同一条路径。失败一律回与「路径不存在」同一份 404（httpx.NoRoute），
// 不回订阅的伪装页：别的三段路径落到 NoRoute，这样探测者分不出这条路径存在。
func (h *Handler) doh(c *gin.Context) {
	ctx := c.Request.Context()
	var msg []byte
	if c.Request.Method == http.MethodPost {
		msg, _ = io.ReadAll(io.LimitReader(c.Request.Body, 513))
	} else if q := c.Query("dns"); len(q) <= dohMaxQuery {
		msg, _ = base64.RawURLEncoding.DecodeString(q)
	}
	out, err := h.svc.ResolveDoH(ctx, service.DoHRequest{Prefix: c.Param("prefix"), Token: c.Param("token"), Msg: msg})
	if err != nil {
		var he *errs.Error
		switch {
		case errors.Is(err, service.ErrPullDenied):
			httpx.NoRoute(c)
		case errors.As(err, &he) && he.Code == errs.RateLimited:
			c.Header("Retry-After", strconv.Itoa(max(he.RetryAfterSeconds, 1)))
			c.Data(http.StatusTooManyRequests, "text/plain; charset=utf-8", []byte("too many requests\n"))
		case errors.Is(err, service.ErrDeliveryUnavailable):
			httpx.Fail(c, err)
		case errors.Is(err, service.ErrBadDNS):
			c.Data(http.StatusBadRequest, "text/plain; charset=utf-8", []byte("bad request\n"))
		default:
			if errs.IsCanceled(ctx, err) {
				plog.From(ctx).Debug("私有 DoH 失败", zap.Error(err))
			} else {
				plog.From(ctx).Error("私有 DoH 失败", zap.Error(err))
			}
			httpx.NoRoute(c)
		}
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/dns-message", out)
}

// blockDecoy 是防御中心拦下订阅拉取时的响应：与所有失败请求同一份伪装 404（带同样的 X-Robots-Tag）。
func (h *Handler) blockDecoy(c *gin.Context) {
	c.Header("X-Robots-Tag", "noindex, nofollow")
	writeDecoy(c)
}

// honeypot 是防御中心要求「给假订阅」时的响应：格式与真订阅一样，节点是占位线路；渲染失败退回伪装 404。
func (h *Handler) honeypot(c *gin.Context) {
	c.Header("X-Robots-Tag", "noindex, nofollow")
	res, err := h.svc.Decoy(c.Request.Context(), service.DecoyRequest{Target: subscribeTarget(c)})
	if err != nil {
		writeDecoy(c)
		return
	}
	c.Header("Subscription-Userinfo", formatUserinfo(res.Userinfo))
	c.Header("Profile-Update-Interval", strconv.Itoa(res.UpdateIntervalHours))
	c.Header("Cache-Control", "no-store, no-cache, must-revalidate")
	if res.ContentDisposition != "" {
		c.Header("Content-Disposition", res.ContentDisposition)
	}
	c.Data(http.StatusOK, res.ContentType, res.Body)
}

// servesImportPage 报告这次请求回导入页而不是订阅正文：店铺域名的 /import，或浏览器打开订阅链接（不带 target）。
// 防御中心按它选判定（导入页不按链接预览拒收），所以和 subscribe 的分支是同一个判断。
func (h *Handler) servesImportPage(c *gin.Context) bool {
	if h.importShell == nil {
		return false
	}
	if c.FullPath() == "/import" {
		return true
	}
	return subscribeTarget(c) == "" && wantsImportPage(c.GetHeader("Accept"), c.Request.UserAgent(), c.GetHeader("Sec-Fetch-Dest"), c.GetHeader("Sec-Fetch-Mode"))
}

// importPage 是浏览器打开订阅链接时的导入页（import_page.go）。失败与订阅拉取同一份伪装 404；
// 页面不走 Pull，所以不渲染节点、不占拉取限流额度、不写拉取日志。
func (h *Handler) importPage(c *gin.Context) {
	shop, _ := domainrole.CurrentShop(c)
	h.showImport(c, service.ImportRequest{Host: c.Request.Host, Prefix: c.Param("prefix"), Token: c.Param("token"), ShopOwner: shop.Owner})
}

func (h *Handler) shopImport(c *gin.Context) {
	shop, ok := domainrole.CurrentShop(c)
	if !ok || h.importShell == nil {
		c.Abort()
		writeDecoy(c)
		return
	}
	u, err := url.Parse(shop.ImportLink(c))
	if err != nil || u.Host == "" {
		// 导入页的封存 cookie 只有 10 分钟、只在兑换的那个浏览器里：过期或换了浏览器就回兑换页，
		// 再输一次兑换码就能取回链接（xiaobai 12-20 定）。店铺域名是公开的，这里不需要伪装。
		c.Abort()
		c.Header("Cache-Control", "no-store")
		c.Redirect(http.StatusSeeOther, "/redeem#expired")
		return
	}
	prefix, token, ok := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if !ok || token == "" {
		c.Abort()
		writeDecoy(c)
		return
	}
	c.AddParam("prefix", prefix)
	c.AddParam("token", token)
}

func (h *Handler) showImport(c *gin.Context, req service.ImportRequest) {
	ctx := c.Request.Context()
	view, err := h.svc.ImportPage(ctx, req)
	if err != nil {
		if errors.Is(err, service.ErrDeliveryUnavailable) {
			httpx.Fail(c, err)
			return
		}
		if errors.Is(err, service.ErrImportClosed) {
			// 导入窗口关着：不算猜令牌，伪装 404
		} else if errors.Is(err, service.ErrPullDenied) {
			h.noteDenied(c)
		} else {
			plog.From(ctx).Error("订阅导入页失败", zap.Error(err))
		}
		writeDecoy(c)
		return
	}
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	nonce := base64.RawURLEncoding.EncodeToString(raw[:])
	body, err := renderImportPage(h.importShell, view, nonce)
	if err != nil {
		plog.From(ctx).Error("订阅导入页渲染失败", zap.Error(err))
		writeDecoy(c)
		return
	}
	h.svc.NoteImportView(ctx, importDevice(c.Request.UserAgent()))
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Security-Policy", importPageCSP(nonce))
	c.Data(http.StatusOK, "text/html; charset=utf-8", body)
}

// importEvent 收导入页脚本报上来的点击（复制、一键导入）：只记统计，任何情况都回 204，不暴露路径真假。
func (h *Handler) importEvent(c *gin.Context) {
	body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 65))
	h.svc.NoteImportEvent(c.Request.Context(), c.Param("prefix"), c.Param("token"), string(body))
	httpx.NoContent(c)
}
