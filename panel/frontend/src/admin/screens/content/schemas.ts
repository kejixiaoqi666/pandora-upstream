import { z } from 'zod'

const uuid = z.string().uuid()
const time = z.string()

// ---------------------------------------------------------------------------
// 公告（announce.go：publish_at / expires_at 是无 omitempty 的指针，缺值为 null）
// ---------------------------------------------------------------------------
export const SEVERITIES = ['info', 'notice', 'warning', 'critical'] as const
export type Severity = (typeof SEVERITIES)[number]
const ANN_STATUSES = ['draft', 'scheduled', 'published', 'withdrawn'] as const
export type AnnStatus = (typeof ANN_STATUSES)[number]

const planRef = z.object({ id: uuid, name: z.string(), status: z.string() })
const groupRef = z.object({ id: uuid, name: z.string() })

const announcementSchema = z.object({
  id: uuid,
  title: z.string(),
  body: z.string(),
  severity: z.enum(SEVERITIES),
  pinned: z.boolean(),
  status: z.enum(ANN_STATUSES),
  version: z.number().int(),
  target_plan_ids: z.array(uuid),
  /** status 为 missing 表示套餐已删（名字回「不可用套餐」） */
  plan_targets: z.array(planRef),
  target_user_group_ids: z.array(uuid),
  user_group_targets: z.array(groupRef),
  publish_at: time.nullable(),
  expires_at: time.nullable(),
  created_at: time,
})
export type Announcement = z.output<typeof announcementSchema>

export const announcementsResponse = z.object({
  announcements: z.array(announcementSchema),
  plans: z.array(planRef),
  user_groups: z.array(groupRef),
})
export type AnnouncementsData = z.output<typeof announcementsResponse>

export const annSaved = z.object({ id: uuid, status: z.enum(ANN_STATUSES), version: z.number().int() })
export const annWithdrawn = z.object({ ok: z.literal(true), version: z.number().int() })

// ---------------------------------------------------------------------------
// 知识库（content/model Page：category / summary / 日期 / 作者都是 omitempty）
// ---------------------------------------------------------------------------
export const KINDS = ['kb_article', 'tutorial', 'page', 'legal'] as const
export type Kind = (typeof KINDS)[number]
const PAGE_STATUSES = ['draft', 'published', 'archived'] as const
export const VISIBILITIES = ['authenticated', 'internal'] as const
export type Visibility = (typeof VISIBILITIES)[number]

export const pageSchema = z.object({
  id: uuid,
  slug: z.string(),
  kind: z.enum(KINDS),
  category: z.string().optional(),
  version: z.number().int(),
  title: z.string(),
  summary: z.string().optional(),
  /** 只有单版本接口带正文 */
  body: z.string().optional(),
  sanitizer_version: z.string(),
  target_plan_ids: z.array(uuid),
  visibility: z.enum(VISIBILITIES),
  status: z.enum(PAGE_STATUSES),
  review_due_at: time.optional(),
  published_at: time.optional(),
  created_at: time,
  updated_at: time,
  latest_version: z.number().int().optional(),
  is_latest_in_audience: z.boolean().optional(),
  /** 版本作者只在列表里有 */
  created_by: uuid.optional(),
  created_by_name: z.string().optional(),
})
export type Page = z.output<typeof pageSchema>

export const pagesResponse = z.object({ pages: z.array(pageSchema) })
export const pageResponse = z.object({ page: pageSchema })
export const pageSaved = z.object({ page: z.object({ id: uuid, slug: z.string(), version: z.number().int(), status: z.enum(['draft', 'published']) }) })
export const pageArchived = z.object({ page: z.object({ id: uuid, version: z.number().int(), status: z.literal('archived'), already_archived: z.boolean() }) })

// ---------------------------------------------------------------------------
// 主题与插槽（R19：tokens 分 light / dark 两组；无主题时 themes 为 null）
// 后台列表回库里原样的 tokens。保存时 light / dark 都可以不出现
// （appearance.normalizeTokens：两组都可省略），缺的组按空对象收。
// 组内必须是字符串；多出来的键或非字符串值让这一行解析失败。
// ---------------------------------------------------------------------------
const tokenGroup = z.record(z.string(), z.string())
const themeSchema = z.object({
  id: uuid,
  code: z.string(),
  name: z.string(),
  is_builtin: z.boolean(),
  /** 用户端界面（site_themes.skin）：classic 是现有界面，topnav 是顶栏主题，vitayr / aurora 照 Xboard 同名主题 */
  skin: z.enum(['classic', 'topnav', 'vitayr', 'aurora']).catch('classic'),
  is_active: z.boolean(),
  tokens: z.object({ light: tokenGroup.default({}), dark: tokenGroup.default({}) }).strict(),
  branding: z.record(z.string(), z.unknown()).catch({}),
})
export type Theme = z.output<typeof themeSchema>
export const themesResponse = z.object({ themes: z.array(themeSchema).nullable() })
export const themeSaved = z.object({ saved: z.literal(true) })
export const themeActivated = z.object({ activated: z.literal(true) })
export const themeDeleted = z.object({ deleted: z.literal(true) })

const slotSchema = z.object({
  key: z.string(),
  label: z.string(),
  where: z.string(),
  content: z.string(),
  enabled: z.boolean(),
  /** 数据库会话时区的 YYYY-MM-DD HH24:MI；从没保存过的插槽位没有 */
  updated_at: z.string().optional(),
})
export type Slot = z.output<typeof slotSchema>
export const slotsResponse = z.object({ slots: z.array(slotSchema) })
/** 内容为空时净化器回 nil，dropped 就是 null（契约写 string[]，按代码事实收） */
export const slotSaved = z.object({ saved: z.literal(true), dropped: z.array(z.string()).nullable() })

// ---------------------------------------------------------------------------
// 站点设置：形状只在 admin/site.ts 定义一次，外框与本页共用
// ---------------------------------------------------------------------------
// 站点设置（GET/POST v1/settings/site）；放在这里而不是 admin/site.ts，测试与冒烟（node 侧 tsconfig）引它时不带进 tsx 运行时；SEO 三项给用户端入口页用。
// url 是后台存的主域名（空 = 用安装时的地址 url_fallback），只影响链接；url_fallback 只读，POST 不收
export const siteSettingsSchema = z.object({
  name: z.string(),
  timezone: z.string(),
  seo_keywords: z.string(),
  seo_description: z.string(),
  allow_indexing: z.boolean(),
  url: z.string(),
  url_fallback: z.string(),
})

// ---------------------------------------------------------------------------
// 首页设置（GET/POST v1/settings/home）：用户端根地址给未登录访客看的介绍与常见问题；套餐与价格取自套餐目录，不在这里
// ---------------------------------------------------------------------------
export const homeSettingsSchema = z.object({
  enabled: z.boolean(),
  intro: z.string(),
  faq: z.array(z.object({ q: z.string(), a: z.string() })),
})
export type HomeSettings = z.output<typeof homeSettingsSchema>

// ---------------------------------------------------------------------------
// 客户端下载设置（GET/POST v1/settings/downloads）：按系统列出 App 的官方下载页，用户端「添加到 App」里给下载入口。
// platform 不收窄成枚举：库里被手工改坏的行也要能在后台看见、改掉（用户端用的公开接口 v1/client-downloads 已经把坏行丢了）
// ---------------------------------------------------------------------------
export const downloadsSettingsSchema = z.object({
  apps: z.array(z.object({ platform: z.string(), name: z.string(), url: z.string() })),
})
export type DownloadsSettings = z.output<typeof downloadsSettingsSchema>

// ---------------------------------------------------------------------------
// 套餐目录子集（GET v1/plans）：知识库「限定套餐」只要名字与状态
// ---------------------------------------------------------------------------
export const planCatalogResponse = z.object({ plans: z.array(z.object({ id: uuid, name: z.string(), status: z.enum(['draft', 'active', 'archived']) })) })
