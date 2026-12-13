package handler

// 礼品卡兑换页：GET /redeem 下发前端构建出的单页（用户端产物里的 redeem.html，vite --mode redeem），
// 脚本与样式都内联、带 nonce 占位，这里每次请求换成随机 nonce。页面只调同源的 /v1/reseller-cards/*。
// 兑换页是所有分销商共用的中性页面：不带站点名、不带任何分销商的品牌（品牌只在订阅导入页上）。
// 兑换站可以是单独的域名：它不在官网、订阅、通信、支付任何一类域名里，按域名分工放行，由 nginx 只放行
// /redeem 与 /v1/reseller-cards/ 两条路径（见 .agents/rules/module-reseller.md）。

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

var _ route.RootModule = (*Handler)(nil)

const redeemNonceMark = "__NONCE__"

// RedeemPath 是兑换页的路径。
const RedeemPath = "/redeem"

func redeemPageCSP(nonce string) string {
	return "default-src 'none'; img-src data:; style-src 'nonce-" + nonce + "'; script-src 'nonce-" + nonce +
		"'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}

// UseRedeemPage 接上前端构建出的兑换页。没构建（仓库里的占位产物）或形状不对时不接，/redeem 回 404。
func (h *Handler) UseRedeemPage(shell []byte) error {
	s := string(shell)
	if !strings.Contains(s, redeemNonceMark) {
		return errors.New("兑换页模板缺少 nonce 占位")
	}
	if strings.Contains(s, ` src="./`) || strings.Contains(s, ` href="./`) {
		return errors.New("兑换页模板引用了外部文件")
	}
	h.redeemShell = shell
	return nil
}

// RegisterRoot 在 public 根路径挂兑换页。
func (h *Handler) RegisterRoot(r gin.IRoutes) {
	r.GET(RedeemPath, h.redeemPage)
	r.HEAD(RedeemPath, h.redeemPage)
}

func (h *Handler) redeemPage(c *gin.Context) {
	if h.redeemShell == nil {
		httpx.NoRoute(c)
		return
	}
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	nonce := base64.RawURLEncoding.EncodeToString(raw[:])
	body := strings.ReplaceAll(string(h.redeemShell), redeemNonceMark, nonce)
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Robots-Tag", "noindex, nofollow")
	c.Header("Content-Security-Policy", redeemPageCSP(nonce))
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(body))
}
