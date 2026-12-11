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

// SourceNotice 是「用户碰壁」的来源：页面没崩，但用户落到了走不下去的提示（「这一份现在不能这样操作」「这单没有付成」）。
// 这类不是报错，记 Info、msg 用 NoticeMessage，不进前端报错排行；每小时报错分组单独按天看它新冒出或变多（prod-ops「用户碰壁」）。
const SourceNotice = "notice"

// NoticeMessage 是「用户碰壁」日志的 msg；改了要同步 panel/deploy/error-groups.sh。
const NoticeMessage = "用户碰壁"

// 各字段写进日志前的上限（按字符）。
const (
	maxMessage    = 300
	maxStack      = 1500
	maxStackLines = 12
	maxPage       = 120
	maxName       = 60
)

// Report 是一次上报，字段都来自浏览器、未经信任。
type Report struct {
	// App 是哪个入口：customer 或 admin（由路由定，不由浏览器填）。
	App string
	// Source 是谁接住的：root、shell、screen 三个错误边界，全局的 error、unhandledrejection，
	// 或 boot（前端整页没起来，由入口页最先加载的启动哨兵 core/boot-guard.js 报）；notice 是用户碰壁（见 SourceNotice），这时 Name 是提示代号。
	Source  string
	Name    string
	Message string
	Stack   string
	// Page 是出错时的 hash 路由。
	Page string
	// Probe 是启动哨兵的能力探测：一位一项内置 API 有没有（core/boot-guard.js 的 probe），用来估真实引擎版本，
	// UA 自报的不可信。只收 1 到 16 位的 0/1 串，别的形状不记。
	Probe string
}

// Service 只写日志，没有依赖。
type Service struct{}

// New 构造 Service。
func New() *Service { return &Service{} }

// Record 脱敏后写一条 warn 日志；UA 从请求来源信息里取（不用浏览器自报的），只记家族、内核主版本与系统，不记原文。
func (s *Service) Record(ctx context.Context, r Report) {
	ua := reqmeta.From(ctx).UserAgent
	b := ClassifyBrowser(ua)
	if r.Source == SourceNotice {
		// 代号的形状 handler 已经核过；只记代号、页面与浏览器，没有消息与栈
		plog.From(ctx).Info(NoticeMessage,
			zap.String("app", r.App),
			zap.String("kind", r.Name),
			zap.String("browser", b.Family),
			zap.String("page", Page(r.Page)),
		)
		return
	}
	message := Scrub(oneLine(r.Message), maxMessage)
	if message == "" {
		message = "(空)"
	}
	fields := []zap.Field{
		zap.String("app", r.App),
		zap.String("source", r.Source),
		zap.String("name", Scrub(oneLine(r.Name), maxName)),
		zap.String("message", message),
		zap.String("browser", b.Family),
		zap.String("engine", b.Engine),
		zap.String("os", b.OS),
		zap.String("page", Page(r.Page)),
		zap.String("stack", scrubStack(r.Stack)),
	}
	if probeRe.MatchString(r.Probe) {
		fields = append(fields, zap.String("probe", r.Probe))
	}
	plog.From(ctx).Warn(LogMessage, fields...)
}

// probeRe 是能力探测串的样子；panel/deploy/error-groups.sh 按位解读。
var probeRe = regexp.MustCompile(`^[01]{1,16}$`)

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
	// 查询串：? 或 & 后面跟着 键=值（含相对地址里的，如 ./x?email=…）。
	queryRe = regexp.MustCompile(`[?&][^\s"'()<>?&=]*=[^\s"'()<>]*`)
	// 带百分号编码的整段（%40 可还原成邮箱、编码过的令牌），整段换掉。
	encodedRe = regexp.MustCompile(`[^\s"'()<>]*%[0-9A-Fa-f]{2}[^\s"'()<>]*`)
	// 静态资源文件名，可带 :行:列。
	assetRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,80}\.(?:m?js|css|html|wasm)(?::\d{1,7}){0,2}$`)
	// 查询参数里的键值（不在 URL 里的，如消息里拼进去的 "token=xxx"）。
	paramRe = regexp.MustCompile(`(?i)\b(token|access_token|refresh_token|code|key|secret|password|passwd|pwd|sig|signature|auth|session|sid)=([^\s&"']+)`)
)

// Scrub 把一段报错文本脱敏并截到 max 个字符。
func Scrub(s string, max int) string {
	s = jwtRe.ReplaceAllString(s, "[jwt]")
	s = urlRe.ReplaceAllStringFunc(s, shortURL)
	s = paramRe.ReplaceAllString(s, "$1=[redacted]")
	s = queryRe.ReplaceAllString(s, "?[query]")
	s = emailRe.ReplaceAllString(s, "[email]")
	s = encodedRe.ReplaceAllString(s, "[encoded]")
	s = phoneRe.ReplaceAllString(s, "${1}[phone]${2}")
	s = runRe.ReplaceAllStringFunc(s, func(run string) string {
		if secretLike(run) {
			return "[redacted]"
		}
		return run
	})
	return clip(strings.ToValidUTF8(s, ""), max)
}

// shortURL 只留静态资源的文件名加行列号（栈里的帧），其余 URL 只留协议：主机、前面的路径（后台前缀、订阅路径）、
// 查询与锚点一律不留，最后一段不是脚本文件名的（可能是订阅令牌）也不留。
func shortURL(u string) string {
	scheme, rest, _ := strings.Cut(u, "://")
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}
	last := rest
	if i := strings.LastIndex(rest, "/"); i >= 0 {
		last = rest[i+1:]
	}
	if assetRe.MatchString(last) {
		return last
	}
	return "[" + strings.ToLower(scheme) + "]"
}

// secretLike 判断一个 16 字符以上的串是不是随机串。按 - 与 _ 切开逐段看，任一段 16 字符以上且满足其一就算：
// 带数字、全是小写或全是大写（没有大小写起伏的长串不是标识符）、大写占字母三成以上
// （base64url 令牌约一半是大写；驼峰标识符如 ResizeObserverLoopCompleted 只有一两成）。
// 字母数字混合的整串不论段长也算（哈希、编号拼接）。宁可误抹报错里的长单词，不放过令牌。
func secretLike(run string) bool {
	var letters, digits int
	for _, r := range run {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case unicode.IsLetter(r):
			letters++
		}
	}
	if digits > 0 && letters > 0 || digits >= 16 {
		return true
	}
	for _, seg := range strings.FieldsFunc(run, func(r rune) bool { return r == '-' || r == '_' }) {
		if utf8.RuneCountInString(seg) < 16 {
			continue
		}
		var lower, upper int
		for _, r := range seg {
			if unicode.IsUpper(r) {
				upper++
			} else if unicode.IsLower(r) {
				lower++
			}
		}
		if upper == 0 || lower == 0 || upper*10 >= (upper+lower)*3 {
			return true
		}
	}
	return false
}

// pageWordRe 是路由第一段（模块名）可以原样保留的样子：一到四个 12 字母以内的小写词用短横线连起来（orders、quick-login）。
var pageWordRe = regexp.MustCompile(`^[a-z]{1,12}(?:-[a-z]{1,12}){0,3}$`)

// Page 把 hash 路由归一成模板：只留第一段的模块名，后面各段（编号、令牌、子页）一律换成 :x，去掉查询；
// 第一段不像模块名时也是 :x。
func Page(p string) string {
	p = strings.TrimPrefix(strings.TrimSpace(p), "#")
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	segs := strings.FieldsFunc(p, func(r rune) bool { return r == '/' })
	if len(segs) == 0 {
		return "/"
	}
	if len(segs) > 6 {
		segs = segs[:6]
	}
	for i, s := range segs {
		if i > 0 || !pageWordRe.MatchString(s) {
			segs[i] = ":x"
		}
	}
	return "/" + strings.Join(segs, "/")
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
