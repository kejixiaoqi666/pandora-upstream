package handler

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/module/subscription/service"
)

// 订阅导入页：浏览器打开订阅链接时的页面。页面本身是前端构建出的单个 HTML（panel/frontend/src/customer/import，
// vite --mode import），脚本、样式、图标都内联，因为订阅域名上 nginx 只放行拉取路径、引不到 /assets/。
// 这里只把占位换掉：__NONCE__ 换成本次请求的随机 nonce（CSP 只放行带它的内联脚本与样式），
// __IMPORT_DATA__ 换成本页数据（JSON，json.Marshal 把 < > & 转成 \u003c 等，写不出 </script>）。
// 深链与各设备的 App 名单在前端的 customer/screens/common/clients.ts，与用户端「添加到 App」同一份。

const (
	importNonceMark = "__NONCE__"
	importDataMark  = "__IMPORT_DATA__"
)

// importPageCSP 是导入页的 CSP（响应头）：除了带 nonce 的内联脚本与样式、data: 图片（App 图标），什么都不引；
// connect-src 'self' 给统计的 sendBeacon。
func importPageCSP(nonce string) string {
	return "default-src 'none'; img-src data:; style-src 'nonce-" + nonce + "'; script-src 'nonce-" + nonce +
		"'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}

// importPageData 是写进页面的数据；键名与前端 customer/import/logic.ts 的 ImportData 一致。
type importPageData struct {
	Title                  string `json:"title"`
	Plan                   string `json:"plan"`
	Profile                string `json:"profile"`
	Link                   string `json:"link"`
	ShadowrocketConfigLink string `json:"shadowrocket_config_link"`
	Used                   int64  `json:"used"`
	Total                  int64  `json:"total"`
	ExpireText             string `json:"expire_text"`
	Expired                bool   `json:"expired"`
	Paused                 bool   `json:"paused"`
	Pending                bool   `json:"pending"`
	RenewURL               string `json:"renew_url"`
	ShortlinkURL           string `json:"shortlink_url"`
	TelegramURL            string `json:"telegram_url"`
	// Tagline、Intro 是分销商的品牌简介与介绍（只有分销导入页有）
	Tagline string `json:"tagline"`
	Intro   string `json:"intro"`
}

// checkImportShell 确认构建出的页面每个占位恰好一处（数据一处、nonce 至少一处），且不引任何外部文件。
func checkImportShell(shell []byte) error {
	s := string(shell)
	if strings.Count(s, importDataMark) != 1 || !strings.Contains(s, importNonceMark) {
		return errors.New("导入页模板缺少占位")
	}
	if strings.Contains(s, ` src="./`) || strings.Contains(s, ` href="./`) {
		return errors.New("导入页模板引用了外部文件")
	}
	return nil
}

func renderImportPage(shell []byte, v service.ImportView, nonce string) ([]byte, error) {
	title := v.SiteName
	if v.Label != "" {
		title = v.Label
	}
	data, err := json.Marshal(importPageData{
		Title: title, Plan: v.PlanName, Profile: v.ProfileName, Link: v.Link, ShadowrocketConfigLink: v.ShadowrocketConfigLink, Used: v.Used, Total: v.Total,
		ExpireText: v.ExpireText, Expired: v.Expired, Paused: v.Paused, Pending: v.Pending, RenewURL: v.RenewURL,
		ShortlinkURL: v.ShortlinkURL, TelegramURL: v.TelegramURL, Tagline: v.Tagline, Intro: v.Intro,
	})
	if err != nil {
		return nil, err
	}
	// 一遍替换：换进去的数据里即使有占位字样也不会再被换
	return []byte(strings.NewReplacer(importNonceMark, nonce, importDataMark, string(data)).Replace(string(shell))), nil
}

// wantsImportPage 判断是不是人用浏览器在打开链接：没指定格式，且是浏览器的导航请求。
// 订阅客户端的 UA 认得出的一律不算（它们要的是配置文件）。
func wantsImportPage(accept, ua, fetchDest, fetchMode string) bool {
	if fetchDest == "document" && fetchMode == "navigate" {
		return render.UAFamily(ua) == "other"
	}
	return strings.Contains(accept, "text/html") && strings.HasPrefix(ua, "Mozilla/") && render.UAFamily(ua) == "other"
}

// importDevice 按 UA 猜设备，和用户端的 detectDevice 同口径。
func importDevice(ua string) string {
	switch {
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"), strings.Contains(ua, "iPod"):
		return "ios"
	case strings.Contains(ua, "Android"):
		return "android"
	case strings.Contains(ua, "Windows"):
		return "windows"
	case strings.Contains(ua, "Macintosh"), strings.Contains(ua, "Mac OS"):
		return "mac"
	}
	return "other"
}
