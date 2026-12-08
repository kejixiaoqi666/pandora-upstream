package service

import (
	"regexp"
	"strings"
)

// Browser 是从 UA 认出的浏览器：家族（国内的壳浏览器单独认）、内核与主版本、系统。认不出的是 other。
type Browser struct {
	Family string
	Engine string
	OS     string
}

// families 按顺序匹配，先认国内的壳与 App 内置浏览器（它们的 UA 里也带 Chrome、Safari），最后才是原生浏览器。
// 360 很多时候不在 UA 里自报，那时只能落到 chrome；engine 里的老版本 Chromium 内核是线索。
var families = []struct {
	name    string
	markers []string
}{
	{"wechat", []string{"micromessenger"}},
	{"qq-app", []string{" qq/"}},
	{"dingtalk", []string{"dingtalk"}},
	{"alipay", []string{"alipayclient"}},
	{"360", []string{"360se", "360ee", "qihu", "360browser", "qihoobrowser"}},
	{"qq", []string{"mqqbrowser", "qqbrowser"}},
	{"sogou", []string{"metasr", "sogoumobilebrowser", "sogousearch"}},
	{"uc", []string{"ucbrowser", "ucweb"}},
	{"quark", []string{"quark/"}},
	{"baidu", []string{"baiduboxapp", "bidubrowser", "baidubrowser"}},
	{"liebao", []string{"lbbrowser"}},
	{"2345", []string{"2345explorer", "mb2345browser"}},
	{"maxthon", []string{"maxthon"}},
	{"huawei", []string{"huaweibrowser"}},
	{"xiaomi", []string{"miuibrowser", "xiaomi/miuibrowser"}},
	{"vivo", []string{"vivobrowser"}},
	{"oppo", []string{"heytapbrowser", "oppobrowser"}},
	{"samsung", []string{"samsungbrowser"}},
	{"edge", []string{"edg/", "edga/", "edgios/"}},
	{"opera", []string{"opr/", "opera"}},
	{"firefox", []string{"firefox/", "fxios/"}},
	{"chrome", []string{"chrome/", "crios/"}},
	{"safari", []string{"safari/"}},
}

// 主版本只认 1 到 4 位、后面不再跟数字的；超长的只记内核名。
var (
	chromeVerRe  = regexp.MustCompile(`(?:chrome|crios)/(\d+)`)
	firefoxVerRe = regexp.MustCompile(`(?:firefox|fxios)/(\d+)`)
	webkitVerRe  = regexp.MustCompile(`version/(\d+)`)
)

// engineName 是内核名加合理的主版本；版本超过 4 位时只回内核名。
func engineName(name string, re *regexp.Regexp, l string) string {
	v := re.FindStringSubmatch(l)[1]
	if len(v) > 4 {
		return name
	}
	return name + " " + v
}

// ClassifyBrowser 从 UA 认浏览器；只取家族、主版本与系统，不留可识别个人的信息。
func ClassifyBrowser(ua string) Browser {
	l := strings.ToLower(ua)
	b := Browser{Family: "other", OS: classifyOS(l)}
	if l == "" {
		b.Family = "none"
	}
	for _, f := range families {
		if containsAny(l, f.markers) {
			b.Family = f.name
			break
		}
	}
	switch {
	case chromeVerRe.MatchString(l):
		b.Engine = engineName("chromium", chromeVerRe, l)
	case firefoxVerRe.MatchString(l):
		b.Engine = engineName("gecko", firefoxVerRe, l)
	case strings.Contains(l, "applewebkit") && webkitVerRe.MatchString(l):
		b.Engine = engineName("webkit", webkitVerRe, l)
	case strings.Contains(l, "trident/") || strings.Contains(l, "msie "):
		b.Engine = "trident"
	}
	return b
}

func classifyOS(l string) string {
	switch {
	case strings.Contains(l, "harmonyos") || strings.Contains(l, "openharmony"):
		return "harmonyos"
	case strings.Contains(l, "android"):
		return "android"
	case strings.Contains(l, "iphone") || strings.Contains(l, "ipad") || strings.Contains(l, "ipod"):
		return "ios"
	case strings.Contains(l, "windows"):
		return "windows"
	case strings.Contains(l, "mac os x") || strings.Contains(l, "macintosh"):
		return "macos"
	case strings.Contains(l, "cros"):
		return "chromeos"
	case strings.Contains(l, "linux"):
		return "linux"
	default:
		return "other"
	}
}

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}
