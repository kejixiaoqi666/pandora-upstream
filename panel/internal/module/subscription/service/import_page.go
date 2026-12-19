package service

// 订阅导入页：用浏览器打开订阅链接时看到的页面（Xboard 同类的「一键导入」）。
// 认证与拉取同一套（失败一律 ErrPullDenied，handler 回伪装 404），但不渲染节点、不占拉取限流额度、不写拉取日志：
// 打开页面不是一次订阅拉取，混进去会让「在线设备」「来源数」之类的统计失真。
//
// 分销订阅（用户 11-14「批量生成的链接打不开」）也给导入页，但不露站点（与拉取同一口径）：标题与配置名用分销商品牌名
// （没设用套餐名），不显示分销商记的备注，没有续费入口，链接只取分销专用域名组（没配就当不存在）；
// 待激活的不写占位到期日，写「第一次在 App 里更新后开始计时」。打开页面不算第一次使用、不激活。

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/render"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// ImportRequest 是一次导入页请求。
type ImportRequest struct {
	Host      string
	Prefix    string
	Token     string
	ShopOwner uuid.UUID
}

// ImportView 是导入页要显示的内容。
type ImportView struct {
	SiteName               string
	ProfileName            string
	PlanName               string
	Label                  string // 订阅备注；有就当页面标题，没有才显示站点名
	Link                   string // 订阅链接（按用户组的订阅域名生成，与用户端里复制到的一致）
	ShadowrocketConfigLink string // Shadowrocket 完整 .conf 配置链接；与普通 URI 订阅分开
	SiteURL                string
	RenewURL               string // 过期且还能续费时才有
	Used, Total            int64  // Total = 0 表示不限量
	Expire                 time.Time
	ExpireText             string
	Expired                bool
	// Paused 订阅处于不活跃暂停（迁移 00222）：导入页提示去用户端恢复，不当作过期
	Paused  bool
	Pending bool // 分销订阅待激活：ExpireText 是「从什么时候开始计时」，不是到期日
	// ShortlinkURL 是「一键导入失败」时建议用的短链转换网站（后台订阅附加设置），空就不显示；分销导入页恒为空
	ShortlinkURL string
	// TelegramURL 是「一键加入 TG 群」的群链接，空就不显示：零售订阅用后台订阅附加设置里的，分销订阅用分销商自己填的（不回落站点的）
	TelegramURL string
	// Tagline、Intro 是分销商的品牌简介与介绍（只有分销导入页有，零售恒为空）
	Tagline string
	Intro   string
}

// ImportPage 认证后返回导入页内容。
func (s *Service) ImportPage(ctx context.Context, req ImportRequest) (ImportView, error) {
	d, err := s.needDelivery()
	if err != nil {
		return ImportView{}, err
	}
	auth, err := s.authenticate(ctx, d, req.Prefix, req.Token, "browser", "")
	if err != nil {
		return ImportView{}, err
	}
	row, owner := auth.row, auth.owner
	if req.ShopOwner != uuid.Nil && (!row.Reseller || row.UserID != req.ShopOwner) {
		return ImportView{}, ErrPullDenied
	}
	if row.Reseller {
		return s.resellerImportPage(ctx, d, req, auth)
	}
	// 订阅导入限时：窗口关着时导入页同样伪装 404，不能借浏览器确认订阅存在、看到套餐与用量
	cfg, err := d.Settings.SubscriptionDelivery(ctx)
	if err != nil {
		return ImportView{}, err
	}
	if importClosed(cfg.ImportGuard, row, "", auth.verdict, reqmeta.From(ctx).Ops, s.clock()) {
		return ImportView{}, ErrImportClosed
	}
	site, err := s.settings.Site(ctx)
	if err != nil {
		return ImportView{}, err
	}
	plans, err := s.catalog.PlansByIDs(ctx, []uuid.UUID{row.PlanID})
	if err != nil {
		return ImportView{}, err
	}
	ex, err := s.extras.get(ctx, d.Extras, extrasSource{s}, s.clock())
	if err != nil {
		return ImportView{}, err
	}
	label := ""
	if row.Label != nil {
		label = *row.Label
	}
	info := userinfoOf(row)
	loc := siteLocation(site.Timezone)
	link := subscribeURLFor(ex, false, owner.UserGroupID, d.siteBase(ctx), req.Prefix, auth.token)
	v := ImportView{
		SiteName:               site.Name,
		ProfileName:            render.ProfileName(site.Name, label, plans[row.PlanID].Name),
		PlanName:               plans[row.PlanID].Name,
		Label:                  label,
		Link:                   link,
		ShadowrocketConfigLink: shadowrocketConfigURL(link),
		SiteURL:                d.siteBase(ctx),
		Used:                   info.Download,
		Total:                  info.Total,
		Expire:                 shownEnd(row.PeriodEnd, row.Permanent),
		ExpireText:             expireText(row.PeriodEnd, row.Permanent, loc),
		Expired:                auth.verdict == pullExpired,
		Paused:                 auth.verdict == pullPaused,

		ShortlinkURL: ex.settings.ImportShortlinkURL,
		TelegramURL:  ex.settings.ImportTelegramURL,
	}
	if v.Expired {
		v.RenewURL = renewalPageURL(v.SiteURL, row.SubscriptionID)
	}
	return v, nil
}

// resellerImportPage 是分销订阅的导入页：只有分销商品牌名、套餐名、用量与到期，不带站点名、官网与零售域名、备注、续费入口。
func (s *Service) resellerImportPage(ctx context.Context, d *Delivery, req ImportRequest, auth pullAuth) (ImportView, error) {
	row := auth.row
	ex, err := s.extras.get(ctx, d.Extras, extrasSource{s}, s.clock())
	if err != nil {
		return ImportView{}, err
	}
	link := subscribeURLFor(ex, true, auth.owner.UserGroupID, "", req.Prefix, auth.token)
	if link == "" {
		// 没配分销专用域名：不能回落主域名，按不存在处理
		return ImportView{}, ErrPullDenied
	}
	site, err := s.settings.Site(ctx)
	if err != nil {
		return ImportView{}, err
	}
	name, _, err := s.profileOf(ctx, row, site.Name, s.clock())
	if err != nil {
		return ImportView{}, err
	}
	plans, err := s.catalog.PlansByIDs(ctx, []uuid.UUID{row.PlanID})
	if err != nil {
		return ImportView{}, err
	}
	brand, err := s.brands.ImportBrand(ctx, row.UserID)
	if err != nil {
		return ImportView{}, err
	}
	info := userinfoOf(row)
	v := ImportView{
		TelegramURL:            brand.TelegramURL,
		Tagline:                brand.Tagline,
		Intro:                  brand.Intro,
		SiteName:               name,
		ProfileName:            name,
		PlanName:               plans[row.PlanID].Name,
		Link:                   link,
		ShadowrocketConfigLink: shadowrocketConfigURL(link),
		Used:                   info.Download,
		Total:                  info.Total,
		Expire:                 shownEnd(row.PeriodEnd, row.Permanent),
		ExpireText:             expireText(row.PeriodEnd, row.Permanent, siteLocation(site.Timezone)),
		Expired:                auth.verdict == pullExpired,
		Paused:                 auth.verdict == pullPaused,
	}
	if row.ActivationPending {
		v.Expire, v.ExpireText, v.Pending = time.Time{}, resellerPendingExpireText, true
	}
	return v, nil
}

// shadowrocketConfigURL 与托管刷新共用，认证前由 TrimTokenExt 去掉 .conf。
func shadowrocketConfigURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Path == "" {
		return ""
	}
	u.Path = strings.TrimSuffix(u.Path, ".conf") + ".conf"
	q := u.Query()
	q.Set("target", "shadowrocket-config")
	u.RawQuery = q.Encode()
	return u.String()
}

// resellerPendingExpireText 是待激活分销订阅在导入页上的到期说法：占位期末不是真的到期日。
const resellerPendingExpireText = "第一次在 App 里更新后开始计时"
