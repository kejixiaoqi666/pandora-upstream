// Package service 是 appearance 模块的业务层：用户端主题（配色令牌与品牌）、内容插槽（净化后的 HTML），
// 以及用户端一次取齐的外观数据。别的模块只调本包。
//
// 主题与插槽都会渲染进用户端、被所有访客看到，所以写入一律走白名单：令牌只收设计稿的 CSS 变量（tokens.go），
// 品牌只收标语（站点名只认系统设置 site.name），插槽 HTML 经 SanitizeHTML 净化后才落库（sanitize.go）。
// 用户端读取时再按同一套白名单过滤一次（插槽再过一次 SanitizeHTML，结果按原文备忘在进程内），库里被手工改过的行也出不去。
package service

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/appearance/repo"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	settingsvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

// txRunner 是 *tx.Manager 的事务入口。
type txRunner interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
}

// auditWriter 是 audit service 的写入面。
type auditWriter interface {
	Write(ctx context.Context, e auditsvc.Event) error
}

// SiteSettings 是 settings service 的只读面：插槽的更新时间按站点时区显示，站点名也从这里取（PageMeta），站点对外根地址也从这里取（入口页 canonical）。*settingsvc.Service 直接满足。
type SiteSettings interface {
	Site(ctx context.Context) (settingsvc.Site, error)
	SiteURL(ctx context.Context) string
}

// Service 是 appearance 模块对外的业务入口。
type Service struct {
	repo  *repo.Repo
	tx    txRunner
	audit auditWriter
	site  SiteSettings

	// meta 是 PageMeta 的进程内缓存；metaGen 是它的失效代号，保存或激活主题后加一。
	meta    pageMetaCache
	metaGen atomic.Uint64
	// slots 是用户端读插槽时再净化的备忘（slot_memo.go），保存插槽提交后清空。
	slots slotMemo
	// now 是测试用的时钟，nil 表示 time.Now。
	now func() time.Time
}

// New 构造 appearance service。
func New(r *repo.Repo, txm *tx.Manager, audit *auditsvc.Service, site SiteSettings) *Service {
	return &Service{repo: r, tx: txm, audit: audit, site: site}
}

// 审计动作名。
const (
	ActionThemeSave     = "appearance.theme.save"
	ActionThemeActivate = "appearance.theme.activate"
	ActionThemeDelete   = "appearance.theme.delete"
	ActionSlotSave      = "appearance.slot.save"
)

// 用户端界面（site_themes.skin，与迁移 00213 的 CHECK 一致）。
const (
	SkinClassic = "classic"
	SkinTopnav  = "topnav"
	// SkinVitayr、SkinAurora 照 Xboard 同名主题（2026-11-09）：共用左侧栏外框，颜色由前端 skin.css 给，内置主题 tokens 留空。
	SkinVitayr = "vitayr"
	SkinAurora = "aurora"
)

// validSkin 报告 skin 是不是认识的界面。
func validSkin(skin string) bool {
	switch skin {
	case SkinClassic, SkinTopnav, SkinVitayr, SkinAurora:
		return true
	}
	return false
}

// Theme 是一套主题；Tokens、Branding 是 JSON 对象原文。自定义 CSS 停用，不再有这一项。
type Theme struct {
	ID        uuid.UUID
	Code      string
	Name      string
	IsBuiltin bool
	IsActive  bool
	// Skin 是用户端界面：classic、topnav、vitayr 或 aurora（Skin* 常量）。
	Skin     string
	Tokens   json.RawMessage
	Branding json.RawMessage
}

// SaveThemeInput 是新建或编辑主题的输入。
type SaveThemeInput struct {
	Code string
	Name string
	// Create 为 true 表示「新建 / 另存为」：code 已被占用回 409；为 false 时按 code 新建或覆盖（编辑已有主题）。
	Create bool
	// Skin 为空时：新建取 classic，编辑已有主题保持原值。
	Skin     string
	Tokens   json.RawMessage
	Branding json.RawMessage
}

// Slot 是后台插槽列表的一项：位置说明取自 SlotCatalog，内容与开关取自库里（从没保存过的为零值）。
type Slot struct {
	Key     string
	Label   string
	Where   string
	Content string
	Enabled bool
	// UpdatedAt 是站点时区的「YYYY-MM-DD HH:MM」；从没保存过的插槽位为空串。
	UpdatedAt string
}

// SaveSlotInput 是保存一个插槽的输入。
type SaveSlotInput struct {
	Key     string
	Content string
	Enabled bool
}

// PublicAppearance 是用户端渲染需要的全部外观数据。
type PublicAppearance struct {
	// SiteName 是站点名：取系统设置（经 PageMeta 快照，最多晚 30 秒），永不为空。
	SiteName string
	// Theme 是生效主题（已按白名单过滤）；没有生效主题为 nil。
	Theme *Theme
	// Slots 是启用且非空的插槽：键 → 净化后的 HTML；永不为 nil。
	Slots map[string]string
}

// SlotCatalog 是插槽位的说明。
//
// 放在代码里而不是库里：这些位置对应前端模板里的挂载点，两者必须同步改（迁移里的 CHECK 也是这五个，最新一次改在 00062）。
var SlotCatalog = []struct{ Key, Label, Where string }{
	{"customer.login.notice", "登录页提示", "登录框上方，未登录访客可见"},
	{"customer.home.banner", "我的套餐横幅", "我的套餐页最顶部，通栏"},
	{"customer.home.aside", "我的套餐附加卡片", "我的套餐页内容下方"},
	{"customer.subscribe.notice", "我的套餐说明", "「我的套餐」页顶部，横幅下方"},
	{"customer.plans.notice", "选购页说明", "「选购套餐」页顶部，适合放退换与发票说明"},
}

// MaxSlotBytes 是净化后插槽内容的上限（与表上的 CHECK 一致）。
const MaxSlotBytes = 32768

// slotTimeLayout 是插槽更新时间的显示格式。
const slotTimeLayout = "2006-01-02 15:04"

// location 取站点时区；取不到或不认识时用 UTC。
func (s *Service) location(ctx context.Context) *time.Location {
	if s.site == nil {
		return time.UTC
	}
	site, err := s.site.Site(ctx)
	if err != nil {
		return time.UTC
	}
	loc, err := time.LoadLocation(site.Timezone)
	if err != nil {
		return time.UTC
	}
	return loc
}
