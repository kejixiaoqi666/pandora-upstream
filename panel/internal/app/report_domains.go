package app

import (
	"context"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// reportDomains 给系统状态的证书探测列出对外域名：官网、通信域名、订阅域名分组。
type reportDomains struct {
	st  *settingssvc.Service
	sub *subsvc.Service
}

func (a reportDomains) PanelDomains(ctx context.Context) []string {
	out := []string{a.st.SiteURL(ctx), a.st.NodeURL(ctx)}
	return append(out, a.sub.DomainBaseURLs(ctx)...)
}
