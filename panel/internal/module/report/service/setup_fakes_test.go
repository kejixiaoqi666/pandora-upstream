package service

import (
	"context"
	"time"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// setupFakes 是上线清单用的配置读数；零值 = 什么都没配。
type setupFakes struct {
	siteName, siteURL string
	mailOK            bool
	telegram          settingssvc.Telegram
	captcha           string
	providers         []paymentsvc.ProviderView
	plans             int
	domains           int
}

func (f *fakePorts) MailConfigured(context.Context) (bool, error) {
	return f.setup.mailOK, f.err("MailConfigured")
}

func (f *fakePorts) Telegram(context.Context) (settingssvc.Telegram, error) {
	return f.setup.telegram, f.err("Telegram")
}

func (f *fakePorts) SignupCaptchaProvider(context.Context) (string, error) {
	return f.setup.captcha, f.err("SignupCaptchaProvider")
}

func (f *fakePorts) ListProviders(context.Context) ([]paymentsvc.ProviderView, error) {
	return f.setup.providers, f.err("ListProviders")
}

func (f *fakePorts) ListPlans(context.Context, catalogsvc.PlanFilter) ([]catalogsvc.PlanSummary, error) {
	return make([]catalogsvc.PlanSummary, f.setup.plans), f.err("ListPlans")
}

func (f *fakePorts) AdminDomainConfig(context.Context) (subsvc.DomainConfigView, error) {
	g := subsvc.DomainGroupView{Domains: make([]subsvc.DomainView, f.setup.domains)}
	return subsvc.DomainConfigView{Groups: []subsvc.DomainGroupView{g}}, f.err("AdminDomainConfig")
}

// LatestFetchAt 假实现：没有拉取记录（系统状态里该项为 unknown，不影响整体状态）。
func (f *fakePorts) LatestFetchAt(context.Context) (*time.Time, error) { return nil, nil }
