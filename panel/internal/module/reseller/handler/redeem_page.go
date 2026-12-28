package handler

// 公共兑换页 GET /redeem 与分销商分站页 GET /shop：非 JSON 出口（自包含 HTML），按文件在 tools/depguardgen 里放行直接写响应。

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/domainrole"
)

// ---- 兑换页 ----

// 兑换页是前端构建出的单个 HTML（panel/frontend/src/redeem，vite --mode redeem），脚本与样式都内联：
// 它在分销专用订阅域名上下发，那里 nginx 只放行订阅相关路径，引不到 /assets/。这里只把 __NONCE__ 换成本次请求的随机 nonce。
const redeemNonceMark = "__NONCE__"

// UseRedeemPage 接上前端构建出的兑换页（嵌在用户端产物里的 redeem.html）。没构建（仓库里的占位产物）或形状不对时
// 不接、返回原因，GET /redeem 回 404；不挡启动。
func (h *Handler) UseRedeemPage(shell []byte) error {
	if err := checkShell(shell); err != nil {
		return err
	}
	h.redeemShell = shell
	return nil
}

// UseShopPage 接上前端构建出的分站页（shop.html，vite --mode shop），要求同兑换页；没接时 GET /shop 回 404。
func (h *Handler) UseShopPage(shell []byte) error {
	if err := checkShell(shell); err != nil {
		return err
	}
	h.shopShell = shell
	return nil
}

func checkShell(shell []byte) error {
	s := string(shell)
	if !strings.Contains(s, redeemNonceMark) {
		return errors.New("页面模板缺少 nonce 占位")
	}
	if strings.Contains(s, ` src="./`) || strings.Contains(s, ` href="./`) {
		return errors.New("页面模板引用了外部文件")
	}
	return nil
}

// RegisterRoot 挂公共兑换页 GET /redeem 与分站页 GET /shop（不在 /v1 下：客户手里的地址短、好念）。
func (h *Handler) RegisterRoot(r gin.IRoutes) {
	r.GET("/redeem", func(c *gin.Context) { servePage(c, h.redeemShell, "'none'") })
	// 分站付款可能要把表单提交到支付渠道的收银台，所以 form-action 放行 https
	r.GET("/shop", func(c *gin.Context) { servePage(c, h.shopShell, "https:") })
}

// pageCSP 只放行带 nonce 的内联脚本与样式、data: 图片，接口只连同源；formAction 是表单能提交到哪。
func pageCSP(nonce, formAction string) string {
	return "default-src 'none'; img-src data:; style-src 'nonce-" + nonce + "'; script-src 'nonce-" + nonce +
		"'; connect-src 'self'; base-uri 'none'; form-action " + formAction + "; frame-ancestors 'none'"
}

func servePage(c *gin.Context, page []byte, formAction string) {
	if page == nil {
		c.Status(http.StatusNotFound)
		return
	}
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	nonce := base64.RawURLEncoding.EncodeToString(b)
	c.Header("Content-Security-Policy", pageCSP(nonce, formAction))
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	shell := strings.ReplaceAll(string(page), redeemNonceMark, nonce)
	if _, ok := domainrole.CurrentShop(c); ok {
		shell = strings.Replace(shell, "<html ", `<html data-shop="1" `, 1)
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(shell))
}
