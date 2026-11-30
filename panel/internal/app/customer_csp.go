package app

import (
	"context"
	"strconv"
	"sync"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/webapp"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
)

// captchaProviderReader 是用户端入口页 CSP 要的设置读取面；*settingssvc.Service 直接满足（只读服务商，不读 secret、不解封）。
// SignupGeneration 是本进程保存注册设置的次数，保存成功提交后加一：缓存按它失效，后台改完新开的用户端页立刻生效。
type captchaProviderReader interface {
	SignupCaptchaProvider(ctx context.Context) (string, error)
	SignupGeneration() uint64
}

// 入口页 CSP 读设置的进程内缓存：入口页是用户端最热的地址，不能每次打开都多一次查库。
//   - 成功缓存 30 秒；本进程保存了注册设置就立刻失效（serve 是单进程，后台保存也走它），30 秒只是兜底；
//   - 读失败也缓存 5 秒（库慢或挂了时不让每个入口页请求都去等一次超时）；
//   - 同一时刻只有一趟读库（singleflight），读库不持锁、不跟随第一个调用者的取消，上限 2 秒。
const (
	customerCSPCacheTTL    = 30 * time.Second
	customerCSPErrorTTL    = 5 * time.Second
	customerCSPReadTimeout = 2 * time.Second
)

// providerCache 缓存人机验证服务商（含读失败），按 gen 失效。
type providerCache struct {
	read   func(ctx context.Context) (string, error)
	gen    func() uint64
	now    func() time.Time
	ttl    time.Duration
	errTTL time.Duration
	group  singleflight.Group

	mu       sync.Mutex
	value    string
	err      error
	cacheGen uint64
	expireAt time.Time
}

type providerResult struct {
	value string
	err   error
}

func (c *providerCache) get(ctx context.Context) (string, error) {
	g := c.gen()
	c.mu.Lock()
	if c.cacheGen == g && c.now().Before(c.expireAt) {
		v, err := c.value, c.err
		c.mu.Unlock()
		return v, err
	}
	c.mu.Unlock()

	// 键带上 gen：保存之后来的调用不会挂到保存前开始的那趟读库上拿旧值
	r, _, _ := c.group.Do(strconv.FormatUint(g, 10), func() (any, error) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), customerCSPReadTimeout)
		defer cancel()
		v, err := c.read(rctx)
		ttl := c.ttl
		if err != nil {
			ttl = c.errTTL
		}
		c.mu.Lock()
		if c.gen() == g {
			c.value, c.err, c.cacheGen, c.expireAt = v, err, g, c.now().Add(ttl)
		}
		c.mu.Unlock()
		return providerResult{value: v, err: err}, nil
	})
	res := r.(providerResult)
	return res.value, res.err
}

// customerCaptchaCSP 按注册设置给用户端入口页追加 iframe 与人机验证的来源：
//   - frame-src 总有 'self'：「我的套餐」页用隐藏的同源 iframe 打开订阅域名探测页（/v1/sub-probe/frame）；
//     订阅域名本身不进入口页 CSP（入口页对匿名访客一样，列出来就公开了只给某些组的域名），只进探测页按请求生成的 CSP；
//   - 没开人机验证时只多这一项；开了再放行所选那一家的固定来源；
//   - 读设置失败时不放行任何第三方来源（人机验证加载不了，注册会停在人机验证这一步，而不是放宽 CSP）。
func customerCaptchaCSP(settings captchaProviderReader) func(ctx context.Context) webapp.ExtraSources {
	return customerCaptchaCSPWith(&providerCache{
		read: settings.SignupCaptchaProvider, gen: settings.SignupGeneration, now: time.Now,
		ttl: customerCSPCacheTTL, errTTL: customerCSPErrorTTL,
	})
}

func customerCaptchaCSPWith(c *providerCache) func(ctx context.Context) webapp.ExtraSources {
	return func(ctx context.Context) webapp.ExtraSources {
		provider, err := c.get(ctx)
		if err != nil {
			plog.From(ctx).Warn("读取注册设置失败，用户端入口页不放行人机验证来源", zap.Error(err))
			return webapp.ExtraSources{Frame: []string{customerFrameSelf}}
		}
		x := captchaSources(provider)
		x.Frame = append([]string{customerFrameSelf}, x.Frame...)
		return x
	}
}

// adminCaptchaCSP 按注册与登录设置给后台入口页追加人机验证的来源（后台登录页用）。与用户端不同，后台没有同源 iframe，
// 不加 'self'；读设置失败时不放行任何第三方来源（人机验证加载不了，登录停在验证这一步；运维可用
// pandora admin disable-captcha 在服务器上关掉人机验证恢复登录）。
func adminCaptchaCSP(settings captchaProviderReader) func(ctx context.Context) webapp.ExtraSources {
	return adminCaptchaCSPWith(&providerCache{
		read: settings.SignupCaptchaProvider, gen: settings.SignupGeneration, now: time.Now,
		ttl: customerCSPCacheTTL, errTTL: customerCSPErrorTTL,
	})
}

func adminCaptchaCSPWith(c *providerCache) func(ctx context.Context) webapp.ExtraSources {
	return func(ctx context.Context) webapp.ExtraSources {
		provider, err := c.get(ctx)
		if err != nil {
			plog.From(ctx).Warn("读取注册设置失败，后台入口页不放行人机验证来源", zap.Error(err))
			return webapp.ExtraSources{}
		}
		return captchaSources(provider)
	}
}

// customerFrameSelf 是用户端入口页 frame-src 固定带的同源来源（订阅域名探测页）。
const customerFrameSelf = "'self'"

// captchaSources 是各家人机验证要的固定来源，取值照官方文档（2026-10-14 查）：
//   - reCAPTCHA：https://developers.google.com/recaptcha/docs/faq 的 CSP 一节——script-src 只放
//     www.google.com/recaptcha/ 与 www.gstatic.com/recaptcha/，frame-src 放 www.google.com/recaptcha/ 与
//     recaptcha.google.com/recaptcha/。收窄到路径：整个 www.google.com 上有能回调任意函数名的 JSONP 端点，
//     放行整个域名等于给 HTML 注入留了执行脚本的口子。文档没有把 recaptcha.net 列进 CSP（只在国内访问一节出现），
//     前端也只从 www.google.com 加载，所以不加。
//   - Turnstile：https://developers.cloudflare.com/turnstile/reference/content-security-policy/——script-src 与
//     frame-src 都是 https://challenges.cloudflare.com（文档只给到主机）。不收窄到 /turnstile/：部件的 iframe
//     从 /cdn-cgi/challenge-platform/ 下发，frame-src 限在 /turnstile/ 会把部件挡掉；这个主机只做人机验证，
//     没有 JSONP 一类的通用端点。
func captchaSources(provider string) webapp.ExtraSources {
	switch provider {
	case settingssvc.CaptchaRecaptchaV2, settingssvc.CaptchaRecaptchaV3:
		return webapp.ExtraSources{
			Script: []string{"https://www.google.com/recaptcha/", "https://www.gstatic.com/recaptcha/"},
			Frame:  []string{"https://www.google.com/recaptcha/", "https://recaptcha.google.com/recaptcha/"},
		}
	case settingssvc.CaptchaTurnstile:
		return webapp.ExtraSources{
			Script: []string{"https://challenges.cloudflare.com"},
			Frame:  []string{"https://challenges.cloudflare.com"},
		}
	default:
		return webapp.ExtraSources{}
	}
}
