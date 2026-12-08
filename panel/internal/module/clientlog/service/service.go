// Package service 是 clientlog 模块的业务层：把浏览器上报的前端报错脱敏、截短后写进服务日志（serve.log）。
//
// 本模块没有表，也不调别的模块：报错只进日志，巡检（prod-ops 的 check.sh）按消息与浏览器计数。
// 上报来自不可信的浏览器，所以脱敏在这里做，不依赖前端：URL 只留文件名、去掉查询与锚点，
// 邮箱、JWT、手机号、长随机串（令牌、订阅路径）一律换成占位，页面只留路由的固定词。
package service

import (
	"context"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"go.uber.org/zap"
)

// LogMessage 是每条前端报错日志的 msg，巡检按它认出这类日志；改了要同步 check.sh。
const LogMessage = "前端报错"

// 各字段写进日志前的上限（按字符）。
const (
	maxMessage    = 300
	maxStack      = 1500
	maxStackLines = 12
	maxPage       = 120
	maxName       = 60
	maxUA         = 200
)

// Report 是一次上报，字段都来自浏览器、未经信任。
type Report struct {
	// App 是哪个入口：customer 或 admin（由路由定，不由浏览器填）。
	App string
	// Source 是谁接住的：root、shell、screen 三个错误边界，或全局的 error、unhandledrejection。
	Source  string
	Name    string
	Message string
	Stack   string
	// Page 是出错时的 hash 路由。
	Page string
}

// Service 只写日志，没有依赖。
type Service struct{}

// New 构造 Service。
func New() *Service { return &Service{} }

// Record 脱敏后写一条 warn 日志；UA 从请求来源信息里取（不用浏览器自报的），只记家族、内核版本、系统与截短的原文。
func (s *Service) Record(ctx context.Context, r Report) {
	ua := reqmeta.From(ctx).UserAgent
	b := ClassifyBrowser(ua)
	message := Scrub(oneLine(r.Message), maxMessage)
	if message == "" {
		message = "(空)"
	}
	plog.From(ctx).Warn(LogMessage,
		zap.String("app", r.App),
		zap.String("source", r.Source),
		zap.String("name", Scrub(oneLine(r.Name), maxName)),
		zap.String("message", message),
		zap.String("browser", b.Family),
		zap.String("engine", b.Engine),
		zap.String("os", b.OS),
		zap.String("page", Page(r.Page)),
		zap.String("stack", scrubStack(r.Stack)),
		zap.String("ua", Scrub(ua, maxUA)),
	)
}

var (
	// URL：协议到下一个空白或引号、括号为止。
	urlRe = regexp.MustCompile(`(?i)\b(?:https?|wss?|blob|chrome-extension|moz-extension|safari-web-extension|file)://[^\s"'()<>]*`)
	// 邮箱。
	emailRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	// JWT：三段 base64url，以 eyJ 开头。
	jwtRe = regexp.MustCompile(`eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]*`)
	// 中国大陆手机号。
	phoneRe = regexp.MustCompile(`(^|[^0-9])1[3-9][0-9]{9}([^0-9]|$)`)
	// 长串：令牌、订阅路径、会话号、哈希都落在这里，再由 secretLike 判断是不是随机串。
	runRe = regexp.MustCompile(`[A-Za-z0-9_\-]{16,}`)
	// 查询参数里的键值（不在 URL 里的，如消息里拼进去的 "token=xxx"）。
	paramRe = regexp.MustCompile(`(?i)\b(token|access_token|refresh_token|code|key|secret|password|passwd|pwd|sig|signature|auth|session|sid)=([^\s&"']+)`)
)

// Scrub 把一段报错文本脱敏并截到 max 个字符。
func Scrub(s string, max int) string {
	s = jwtRe.ReplaceAllString(s, "[jwt]")
	s = urlRe.ReplaceAllStringFunc(s, shortURL)
	s = emailRe.ReplaceAllString(s, "[email]")
	s = paramRe.ReplaceAllString(s, "$1=[redacted]")
	s = phoneRe.ReplaceAllString(s, "${1}[phone]${2}")
	s = runRe.ReplaceAllStringFunc(s, func(run string) string {
		if secretLike(run) {
			return "[redacted]"
		}
		return run
	})
	return clip(strings.ToValidUTF8(s, ""), max)
}

// shortURL 只留 URL 的最后一段路径（脚本文件名加行列号），去掉协议、主机、前面的路径（后台前缀、订阅路径）与查询、锚点。
func shortURL(u string) string {
	scheme, rest, _ := strings.Cut(u, "://")
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}
	last := rest
	if i := strings.LastIndex(rest, "/"); i >= 0 {
		last = rest[i+1:]
	}
	if last == "" {
		return "[" + strings.ToLower(scheme) + "]"
	}
	return last
}

// secretLike 判断一个 16 字符以上的串是不是随机串：带数字的、或大写字母占字母三成以上的
// （base64url 令牌约一半是大写；驼峰的标识符如 ResizeObserverLoopCompleted 只有一两成）。
func secretLike(run string) bool {
	var letters, upper, digits int
	for _, r := range run {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case unicode.IsUpper(r):
			letters++
			upper++
		case unicode.IsLetter(r):
			letters++
		}
	}
	if digits > 0 && letters > 0 {
		return true
	}
	if digits >= 16 {
		return true
	}
	return letters > 0 && upper*10 >= letters*3
}

// pageWordRe 是路由里可以原样保留的段：小写字母开头、只含小写字母与短横线（如 orders、quick-login）。
var pageWordRe = regexp.MustCompile(`^[a-z][a-z\-]{0,19}$`)

// Page 把 hash 路由归一成只含固定词的模板：去掉查询，其余段（编号、令牌）换成 :x。
func Page(p string) string {
	p = strings.TrimPrefix(strings.TrimSpace(p), "#")
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if p == "" || p == "/" {
		return "/"
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		if !pageWordRe.MatchString(s) {
			segs[i] = ":x"
		}
	}
	return clip("/"+strings.Join(segs, "/"), maxPage)
}

// scrubStack 逐行脱敏，只留前 maxStackLines 行，行内空白压成一个空格。
func scrubStack(stack string) string {
	lines := strings.Split(strings.ReplaceAll(stack, "\r\n", "\n"), "\n")
	out := make([]string, 0, maxStackLines)
	for _, l := range lines {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" {
			continue
		}
		out = append(out, l)
		if len(out) == maxStackLines {
			break
		}
	}
	return Scrub(strings.Join(out, "\n"), maxStack)
}

// oneLine 把换行与连续空白压成一个空格。
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// clip 按字符截到 max，截掉了就在末尾加省略号。
func clip(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}
