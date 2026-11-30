package service

import (
	"context"
	"errors"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// UseLoginCaptcha 只在启动装配时调用：口令登录走与注册、找回、邮件链接登录同一套人机验证（identity 的 VerifyCaptcha）。
func (s *Service) UseLoginCaptcha(captcha MailLinkCaptcha) {
	s.loginCaptcha = captcha
}

var errLoginCaptchaNotWired = errs.Wrap(errs.Internal, errors.New("auth: 登录人机验证未装配"))

// LoginWithCaptcha 是 HTTP 口令登录（用户端与后台）的入口：先过人机验证，再走 Login。
//   - 人机验证在失败计数之前：没解出验证码的请求不占账号的失败名额，脚本不能不解验证码就把别人的账号刷到暂停；
//   - 人机验证在查账号之前：验证码不对时对外只有 captcha 字段的 422，不暴露账号存不存在；
//   - 没开人机验证时 VerifyCaptcha 直接通过，行为与原来的 Login 相同；
//   - 没装配时拒绝登录（失败关闭），不悄悄跳过验证。
func (s *Service) LoginWithCaptcha(ctx context.Context, audience, email, password, captchaToken string) (Tokens, error) {
	if s.loginCaptcha == nil {
		return Tokens{}, errLoginCaptchaNotWired
	}
	if s.issuer(audience) == nil {
		return Tokens{}, errs.Newf(errs.BadRequest, "未知的登录域")
	}
	if err := s.loginCaptcha.VerifyCaptcha(ctx, captchaToken, identitysvc.CaptchaActionLogin); err != nil {
		return Tokens{}, err
	}
	return s.Login(ctx, audience, email, password)
}
