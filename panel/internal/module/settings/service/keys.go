package service

// 设置键与缺省值。缺行即取缺省值；新增一组键就在这里加常量、在对应文件加 X / SetX。
const (
	keySiteName           = "site.name"               // string，1–40 字
	keySiteTimezone       = "site.timezone"           // string，IANA 时区名
	keySiteSEOKeywords    = "site.seo_keywords"       // string，最多 200 字，不含换行
	keySiteSEODescription = "site.seo_description"    // string，最多 160 字，不含换行；空则入口页用主题标语
	keySiteAllowIndexing  = "site.allow_indexing"     // bool，缺省 DefaultSiteAllowIndexing
	keySiteURL            = "site.url"                // string，主域名 scheme://host[:port]，空 = 用配置的 public_base_url（site_url.go）
	keySiteURLPrevious    = "site.url_previous"       // string，上一次改主域名之前的生效值，改 site.url 时一起写
	keySiteURLPrevUntil   = "site.url_previous_until" // 时间（RFC 3339），上一个生效值认到什么时候，改 site.url 时一起写

	keyRegistrationMode  = "auth.registration_mode"  // string：closed / invite_only / open
	keyEmailVerification = "auth.email_verification" // bool

	keyMailHost        = "mail.smtp_host"     // string
	keyMailPort        = "mail.smtp_port"     // int，1–65535
	keyMailEncryption  = "mail.encryption"    // string：ssl / tls / none
	keyMailUsername    = "mail.smtp_username" // string
	keyMailPassword    = "mail.smtp_password" //nolint:gosec // 这是设置键名，不是口令；值经 Sealer 封存后存，AAD 为键名
	keyMailFromAddress = "mail.from_address"  // string，空或邮箱
	keyMailFromName    = "mail.from_name"     // string
)

// 缺省值。
const (
	defaultSiteName = "Pandora"
	// 站点时区缺省北京时间（用户 10-21 定）：用户多在中国大陆，用量切日、收入趋势按它算
	defaultSiteTimezone = "Asia/Shanghai"

	// 新装缺省开放注册；紧急关闭用 auth.registration 开关。
	defaultRegistrationMode = RegistrationOpen
	// 缺省不验证邮箱：没配 SMTP 就开验证等于把注册入口焊死。
	defaultEmailVerification = false

	defaultMailPort       = 465
	defaultMailEncryption = MailEncryptionSSL
)

// DefaultSiteAllowIndexing 是「允许搜索引擎收录用户端首页」的缺省值：关。全仓只在这里定义，入口页与 robots.txt 读不到设置时也用它。
const DefaultSiteAllowIndexing = false

// 站点 SEO 文字的长度上限（按字符数）。
const (
	SiteSEOKeywordsMax    = 200
	SiteSEODescriptionMax = 160
)

// 注册方式。
const (
	RegistrationClosed     = "closed"
	RegistrationInviteOnly = "invite_only"
	RegistrationOpen       = "open"
)

// SMTP 加密方式：ssl 是 465 直连 TLS，tls 是 587 先明文再 STARTTLS，none 不加密。
const (
	MailEncryptionSSL  = "ssl"
	MailEncryptionTLS  = "tls"
	MailEncryptionNone = "none"
)

// Site 是站点级设置（原 tenants 表的站点名、时区）。
type Site struct {
	Name           string
	Timezone       string
	SEOKeywords    string // 用户端入口页 meta keywords
	SEODescription string // 用户端入口页 meta description；空时入口页用主题标语
	AllowIndexing  bool   // 是否允许搜索引擎收录用户端首页
	URL            string // 后台存的主域名（scheme://host[:port]，不带末尾 /）；空 = 用配置的 public_base_url。生效值读 SiteURL
}

// Registration 是存下来的注册设置。实际生效的策略还要看 auth.registration 开关，见 RegistrationPolicy。
type Registration struct {
	Mode              string
	EmailVerification bool
}

// Mail 是 SMTP 发信设置。Password 是解封后的明文，只给发信用；后台展示只看 HasPassword。
type Mail struct {
	Host        string
	Port        int
	Encryption  string
	Username    string
	Password    string
	HasPassword bool
	FromAddress string
	FromName    string
}

// Configured 报告发信配置是否齐全（服务器、端口、发件地址都有）。
func (m Mail) Configured() bool {
	return m.Host != "" && m.Port > 0 && m.FromAddress != ""
}

// MailUpdate 是 SetMail 的输入。Password 为 nil 表示不改，指向空串表示清除，其余为新口令。
type MailUpdate struct {
	Host        string
	Port        int
	Encryption  string
	Username    string
	Password    *string
	FromAddress string
	FromName    string
}

// 降级开关码。
const (
	SwitchAuthRegistration = "auth.registration"
	// SwitchBehaviorTracking 是用户端站内行为记录的总开关（00250 种成关，管理员在后台打开才开始记）：
	// 关闭时 POST /v1/behavior 照样回成功，但不落库（behavior 的 Record 判），浏览器收到后这次访问里不再上报。
	SwitchBehaviorTracking = "behavior.tracking"
	SwitchBillingCheckout  = "billing.checkout"
	SwitchGiftCardRedeem   = "marketing.giftcard.redeem"
	SwitchNotifyEmail      = "notify.email"
	// SwitchNotifyDefenseTelegram 关闭时防御告警只进后台告警中心、不发管理员群组（00171 种成关，管理员在后台打开）。
	SwitchNotifyDefenseTelegram = "notify.defense_telegram"
	// SwitchReleaseInsiderGroup 是内鬼组假订阅的发布开关：迁移种为关闭（暂停），上线验收后在后台打开才生效（00167）。
	SwitchReleaseInsiderGroup = "release.security.insider_group"
	// SwitchReleaseWatchGroups 是观察组诱饵地址的发布开关：迁移种为关闭，上线验收后在后台打开才生效（00217）。
	SwitchReleaseWatchGroups = "release.security.watch_groups"
	// 下面三个是用户端售卖入口的发布开关（00210）：迁移按当时库里是否已经在用来种，在用的种成开，
	// 新装和没用过的种成关，要卖时在管理后台打开。关着时已经买下的权益与已建的订单、在途支付照常，只是不再卖新的。
	// SwitchReleaseNodeShop 管用户端买（或续）独立节点：商品列表、报价、建单。
	SwitchReleaseNodeShop = "release.billing.node_shop"
	// SwitchReleaseOnchain 管易支付渠道里的链上 USDT 方式（usdt.*）：列支付方式与发起支付。
	SwitchReleaseOnchain = "release.billing.onchain"
	// SwitchReleaseTrafficBoost 管用户端买流量加油包：报价与建单。
	SwitchReleaseTrafficBoost = "release.billing.traffic_boost"
	// SwitchReleaseResellerGiftCards 是分销礼品卡的发布开关（00231 种成关）：只管开新卡。关着时新版也不写礼品卡订阅，
	// 回滚到不认识礼品卡的旧程序只换程序时，旧的分销入口里不会冒出客户的订阅；已开出的卡照常取卡密、退款、兑换。
	SwitchReleaseResellerGiftCards = "release.reseller.gift_cards"
	// SwitchReleaseResellerStorefront 是分销商分站的发布开关（00262 种成关）：关着时分销中心不显示「分站」、公开分站页回 404、
	// 不建新的分站单；已建的分站单照常付款、结算、开通。按分销商账号读（全站关着时后台名单里的分销商照样能用）。
	SwitchReleaseResellerStorefront = "release.reseller.storefront"
	// SwitchReleaseResellerShopManaged 只为回滚保留迁移种下的行，不再提供读写入口。
	SwitchReleaseResellerShopManaged = "release.reseller.shop_managed"
	// SwitchReleaseLegacyLink 是旧版（Xboard）订阅地址 /api/v1/client/subscribe?token= 的发布开关：迁移 00186 按库里有没有从 Xboard 迁入的数据来种（有就开，新装的库关），之后在后台可改。
	SwitchReleaseLegacyLink = "release.subscription.legacy_link"
	// SwitchReleaseAdminMCP 是 AI 运维令牌（MCP）的发布开关（00259 种成关）：关着时后台的令牌接口与 POST /v1/mcp 都回 403，
	// 不写 admin_api_tokens。已建的令牌在开关关着时也用不了，打开后照旧（没到期、没吊销的）。
	SwitchReleaseAdminMCP = "release.admin.mcp"
	// SwitchAdminWrites 关闭时后台进入只读模式。
	SwitchAdminWrites = "admin.writes"
	// 下面三个由迁移 00209 按库里是否在用来种：新装和没用过的种为关闭（管理员在后台打开才工作），升级时已经在用的种为开启。
	// SwitchSecurityAccessEvidence 是访问留证：关闭时面板不向节点声明 access_v1，节点发来的上报也丢弃、不落库。
	SwitchSecurityAccessEvidence = "security.access_evidence"
	// SwitchSecurityDeviceProbe 是用户端的设备特征上报：关闭时 POST /v1/me/device 照样回 204，但不落库（identity 的 ReportDevice 判）。
	SwitchSecurityDeviceProbe = "security.device_probe"
	// SwitchSecurityIPIntelFetch 是外部 IP 情报下载（ASN 表、Tor 出口、云厂商地址段）：关闭时定时任务不出网，已有的数据照用。
	SwitchSecurityIPIntelFetch = "security.ip_intel_fetch"
	// SwitchNodeGeoSiteFetch 是分流「域名分类」条件要的 v2fly 域名表下载：关闭时定时任务不出网，已下载的照用（迁移种为开启）。
	// 开着也只在有启用的规则用到域名分类时才下载（node 的 RefreshGeoSite）。
	SwitchNodeGeoSiteFetch = "node.geosite_fetch"
)

// SeedSwitches 是迁移种下的全部开关（00002 种、00064 删去三个核心项后剩下的，加上之后各迁移补种的），按 code 升序；TestSeedSwitchesMatchMigration 对照。
var SeedSwitches = []string{
	SwitchAdminWrites,
	SwitchAuthRegistration,
	SwitchBehaviorTracking,
	SwitchBillingCheckout,
	SwitchGiftCardRedeem,
	SwitchNodeGeoSiteFetch,
	SwitchNotifyDefenseTelegram,
	SwitchNotifyEmail,
	SwitchReleaseAdminMCP,
	SwitchReleaseNodeShop,
	SwitchReleaseOnchain,
	SwitchReleaseTrafficBoost,
	SwitchReleaseResellerGiftCards,
	SwitchReleaseResellerShopManaged,
	SwitchReleaseResellerStorefront,
	SwitchReleaseInsiderGroup,
	SwitchReleaseWatchGroups,
	SwitchReleaseLegacyLink,
	SwitchSecurityAccessEvidence,
	SwitchSecurityDeviceProbe,
	SwitchSecurityIPIntelFetch,
}

// Switch 是一个降级开关；Enabled 为 true 表示功能可用。
type Switch struct {
	Code    string
	Enabled bool
	Reason  *string
	// AccountScoped 为真的发布开关收账号名单；Accounts 是名单（按加入先后），别的开关为空
	AccountScoped bool
	Accounts      []SwitchAccount
}

// 审计动作。
const (
	auditSiteChanged         = "site.settings_changed"
	auditSiteURLChanged      = "site.url_changed"
	auditRegistrationChanged = "registration.settings_changed"
	auditMailChanged         = "mail.settings_changed"
	auditSwitchToggle        = "feature_switch.toggle"
	auditSwitchAccountAdd    = "feature_switch.account_added"
	auditSwitchAccountRemove = "feature_switch.account_removed"

	auditResourceSettings = "settings"
	auditResourceSwitch   = "feature_switch"
)
