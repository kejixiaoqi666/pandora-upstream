import { randomUUID } from 'node:crypto'
import { darkBrandTokens } from '../../../src/styles/brand-palette.ts'
import { COLOR_TOKENS } from '../../../src/styles/design-tokens.ts'
import { DEFAULT_DOWNLOADS, shareActiveTheme, shareSiteName, type MockDownloadApp } from '../appearance-share.ts'
import type { Json, MockContext, MockModule, MockResult } from '../types.ts'
import { mockDate } from '../clock.ts'
import { annJson, anns, promoteDue, saveAnn, withdrawAnn } from './content-announcements.ts'
import type { Ann } from './content-announcements.ts'
import { archivePage, pageJson, pages, publishPage } from './content-pages.ts'
import { GROUPS, PLANS, UUID, decode, err, invalid, isObject, notFound, runes, str, strs } from './content-shared.ts'

// ---------------------------------------------------------------------------
// 主题、插槽、站点时区（appearance.go、site_settings.go）
// ---------------------------------------------------------------------------
const tokenGroup = (mode: 'light' | 'dark') => Object.fromEntries(COLOR_TOKENS.map((t) => [t.name, t[mode]]))

interface MockTheme {
  id: string
  code: string
  name: string
  is_builtin: boolean
  is_active: boolean
  tokens: { light: Record<string, string>; dark: Record<string, string> }
  branding: Record<string, string>
}

// 种子：内置「默认 · 森林绿」生效，另有一套自定义「夜海」演示切换（标语不同）
const themes: MockTheme[] = [
  { id: randomUUID(), code: 'paper', name: '默认 · 森林绿', is_builtin: true, is_active: true, tokens: { light: tokenGroup('light'), dark: tokenGroup('dark') }, branding: {} },
  { id: randomUUID(), code: 'topnav', name: '顶栏', is_builtin: true, is_active: false, tokens: { light: { ...tokenGroup('light'), '--brand': '#2c5a3f', '--brand-hover': '#244c35', '--brand-ink': '#1f3d2b', '--brand-soft': '#dfe8e1', '--brand-tint': '#f3f7f4', '--brand-deep': '#1f3d2b', '--brand-line': '#b4c8ba', '--brand-mark': '#4cbb72', '--on-brand': '#ffffff', '--bg': '#f5f7fa', '--text': '#333333', '--text-2': '#666666', '--border': '#e8e8e8' }, dark: { ...tokenGroup('dark'), ...darkBrandTokens('#2c5a3f') } }, branding: { tagline: '高速网络服务' } },
  {
    id: randomUUID(),
    code: 'night-sea',
    name: '夜海',
    is_builtin: false,
    is_active: false,
    tokens: {
      light: { ...tokenGroup('light'), '--brand': '#2b6cb9', '--brand-hover': '#235a9c', '--brand-ink': '#1d4a80', '--brand-soft': '#dfeaf7', '--brand-tint': '#f1f6fc', '--bg': '#f2f5f8' },
      dark: { ...tokenGroup('dark'), ...darkBrandTokens('#2b6cb9'), '--bg': '#0f1216' },
    },
    branding: { tagline: '一路畅通' },
  },
]

// 与 Go appearance 同一套规则（tokens.go / branding.go）：错误标在 tokens.<组>.<键>、branding.<键> 上
const TOKEN_NAMES = new Set(COLOR_TOKENS.map((t) => t.name))

const TOKEN_BAD = /[;{}<>\\]/

function checkTheme(body: Json, fields: Record<string, string>): { tokens: MockTheme['tokens']; branding: Record<string, string> } {
  const tokens = { light: {}, dark: {} } as MockTheme['tokens']
  const rawTokens = body.tokens ?? {}
  if (!isObject(rawTokens)) fields.tokens = '必须是 {"light":{…},"dark":{…}} 形状的对象'
  else
    for (const [group, vals] of Object.entries(rawTokens)) {
      if (group !== 'light' && group !== 'dark') {
        fields.tokens = `只允许 light 与 dark 两组，不认识：${group}`
        continue
      }
      if (!isObject(vals)) {
        fields.tokens = `${group} 必须是对象`
        continue
      }
      for (const [k, v] of Object.entries(vals)) {
        const value = typeof v === 'string' ? v.trim() : ''
        if (!TOKEN_NAMES.has(k)) fields.tokens = `${group}.${k} 不是设计稿的变量名`
        else if (!value || value.length > 200 || TOKEN_BAD.test(value)) fields[`tokens.${group}.${k}`] = '取值不合法：须为 200 字符以内的非空字符串，不含 ; { } < > \\'
        else tokens[group][k] = value
      }
    }
  const branding: Record<string, string> = {}
  const rawBranding = body.branding ?? {}
  if (!isObject(rawBranding)) {
    fields.branding = '必须是 JSON 对象'
    return { tokens, branding }
  }
  for (const k of Object.keys(rawBranding)) {
    if (k === 'site_name') {
      fields['branding.site_name'] = '站点名不在主题里设置：到「系统设置 → 站点设置」里改'
    } else if (k !== 'tagline') {
      fields.branding = `不认识的品牌字段：${k}（只允许标语）`
    }
  }
  const tagline = str(rawBranding.tagline).trim()
  if (runes(tagline) > 80) fields['branding.tagline'] = '标语最多 80 个字'
  else if (tagline) branding.tagline = tagline
  return { tokens, branding }
}

/** 用户端读路径（Service.Public）：令牌与品牌已经过保存校验；站点名取系统设置，一并写给用户端 */
export function shareAppearance(): void {
  const active = themes.find((t) => t.is_active)
  shareActiveTheme(active ?? null)
  shareSiteName(siteName)
}

async function saveTheme(ctx: MockContext): Promise<MockResult> {
  const decoded = await decode(ctx, { code: 'string', name: 'string', create: 'boolean', tokens: 'object', branding: 'object' })
  if (!decoded.ok) return decoded.result
  const body = decoded.body
  const code = str(body.code).trim().toLowerCase()
  const name = str(body.name).trim()
  const fields: Record<string, string> = {}
  if (!code) fields.code = '主题标识必填'
  else if (!/^[a-z][a-z0-9_-]{1,38}$/.test(code)) fields.code = '主题标识须以小写字母开头，只含小写字母、数字、- 与 _，共 2–39 个字符'
  if (!name || runes(name) > 60) fields.name = '主题名称必填，最多 60 个字'
  const { tokens, branding } = checkTheme(body, fields)
  if (Object.keys(fields).length > 0) return invalid(fields)
  const existing = themes.find((t) => t.code === code)
  if (existing?.is_builtin) return err(422, 'validation_failed', '内置主题不能直接改，请用另一个标识另存为自定义主题')
  if (existing && body.create === true) return err(409, 'conflict', '主题标识已被占用', { code: `主题标识「${code}」已被占用，换一个` })
  if (existing) Object.assign(existing, { name, tokens, branding })
  else themes.push({ id: randomUUID(), code, name, is_builtin: false, is_active: false, tokens, branding })
  themes.sort((a, b) => Number(b.is_builtin) - Number(a.is_builtin) || a.code.localeCompare(b.code))
  if (existing?.is_active) shareAppearance()
  return { status: 200, body: { saved: true } }
}

const SLOT_CATALOG: ReadonlyArray<readonly [string, string, string]> = [
  ['customer.login.notice', '登录页提示', '登录框上方，未登录访客可见'],
  ['customer.home.banner', '我的套餐横幅', '我的套餐页最顶部，通栏'],
  ['customer.home.aside', '我的套餐附加卡片', '我的套餐页内容下方'],
  ['customer.subscribe.notice', '我的套餐说明', '「我的套餐」页顶部，横幅下方'],
  ['customer.plans.notice', '选购页说明', '「选购套餐」页顶部，适合放退换与发票说明'],
]

const stamp = () => mockDate().toISOString().slice(0, 16).replace('T', ' ')

const savedSlots = new Map<string, { content: string; enabled: boolean; updated_at: string }>([
  ['customer.login.notice', { content: '国庆活动：全场 8 折，优惠码 AUTUMN26', enabled: true, updated_at: '2026-09-20 10:12' }],
  ['customer.subscribe.notice', { content: '订阅地址请勿分享，泄露后可在本页一键更换。', enabled: true, updated_at: '2026-09-02 18:40' }],
])

/** 净化的粗略模拟：去掉 script / style 元素与 on* 属性，逐条说明；空内容回 null（与 Go 的 nil 切片一致） */
function sanitize(input: string): { clean: string; dropped: string[] | null } {
  const text = input.trim()
  if (!text) return { clean: '', dropped: null }
  const dropped = new Set<string>()
  const clean = text
    .replace(/<(script|style)\b[^>]*>[\s\S]*?<\/\1>/gi, (_, tag: string) => (dropped.add(`<${tag.toLowerCase()}> 元素已删除`), ''))
    .replace(/\s+on[a-z]+\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)/gi, () => (dropped.add('事件属性 on* 已删除'), ''))
    .trim()
  return { clean, dropped: [...dropped].sort() }
}

let siteTimezone = 'Asia/Shanghai'

// 系统设置的站点名（真后端 site.name）：后台假后端启动时经 shareAppearance 写给用户端，改了立刻再写
let siteName = 'Pandora'

let siteSeoKeywords = ''

let siteSeoDescription = ''

let siteAllowIndexing = false

// 主域名（真后端 site.url，空 = 用安装时的地址 url_fallback）：校验与文案照 Go settings/service/site_url.go，假后端按生产口径只收 https。
// 保存前的连通核对假后端发不了真请求：主机名以 .invalid 结尾的一律当「打不开本面板」，页面上能走到 422 那一支
const SITE_URL_FALLBACK = 'https://panel.example.test'

let siteURL = ''

let nodeURL = ''

// 节点通道传输优先序（照 Go settings 的 node.transport_order：三条通道的一个排列，缺省 grpc → websocket → https）
const NODE_TRANSPORTS = ['grpc', 'websocket', 'https']

let transportOrder = [...NODE_TRANSPORTS]

const transportOrderProblem = (order: unknown): string | null => {
  if (!Array.isArray(order) || order.length !== NODE_TRANSPORTS.length) return '必须把 gRPC、WebSocket、HTTPS 三条通道都排进去，各一次'
  const seen = new Set<string>()
  for (const raw of order) {
    const t = typeof raw === 'string' ? raw.trim().toLowerCase() : ''
    if (!NODE_TRANSPORTS.includes(t)) return '通道只能是 grpc、websocket、https'
    if (seen.has(t)) return '同一条通道不能出现两次'
    seen.add(t)
  }
  return null
}

const domainsView = () => ({
  node: { url: nodeURL || SITE_URL_FALLBACK, stored: nodeURL, fallback: SITE_URL_FALLBACK },
  transport_order: [...transportOrder],
})

const SITE_URL_FORMAT = '请填写完整的地址，如 https://panel.example.com，不带路径和查询串'

const normalizeSiteURL = (raw: string): { url: string } | { error: string } => {
  const v = raw.trim()
  if (!v) return { url: '' }
  // eslint-disable-next-line no-control-regex
  if (v.length > 200 || /[?#\s\u0000-\u001f\u007f]/.test(v)) return { error: SITE_URL_FORMAT }
  const m = /^([a-zA-Z][a-zA-Z0-9+.-]*):\/\/([^/]*)\/?$/.exec(v)
  if (!m) return { error: SITE_URL_FORMAT }
  const scheme = m[1]!.toLowerCase()
  if (scheme === 'http') return { error: '主域名必须使用 https' }
  if (scheme !== 'https') return { error: SITE_URL_FORMAT }
  let u: URL
  try {
    u = new URL(v)
  } catch {
    return { error: SITE_URL_FORMAT }
  }
  const host = u.hostname.replace(/\.$/, '')
  if (u.username || u.password || !host || u.port === '0') return { error: SITE_URL_FORMAT }
  if (host.endsWith('.invalid')) return { error: '这个地址打不开本面板' }
  return { url: `https://${host}${u.port ? `:${u.port}` : ''}` }
}

// 站点 SEO 文字不许含控制字符（同 Go 的 unicode.IsControl）
// eslint-disable-next-line no-control-regex
const SEO_CONTROL = /[\u0000-\u001f\u007f-\u009f]/

const validTimezone = (name: string) => {
  if (!name || name === 'Local' || name.length > 64) return false
  try {
    new Intl.DateTimeFormat('en-US', { timeZone: name })
    return true
  } catch {
    return false
  }
}

let homeEnabled = true

let homeIntro = ''

let homeFaq: Array<{ q: string; a: string }> = []

const normalizeMultiline = (s: string) => s.replace(/\r\n?/g, '\n').trim()

// eslint-disable-next-line no-control-regex
const HOME_CONTROL = /[\u0000-\u0009\u000b-\u001f\u007f-\u009f]/

// eslint-disable-next-line no-control-regex
const LINE_CONTROL = /[\u0000-\u001f\u007f-\u009f]/

const homeBody = () => ({ enabled: homeEnabled, intro: homeIntro, faq: homeFaq.map((x) => ({ ...x })) })

// 客户端下载（settings/service/downloads.go）：整份替换；规则与文案照 Go，改一边要改另一边
let downloads: MockDownloadApp[] = DEFAULT_DOWNLOADS.map((a) => ({ ...a }))

const DOWNLOAD_PLATFORMS = ['ios', 'android', 'mac', 'windows']

// eslint-disable-next-line no-control-regex
const URL_SPACE_OR_CONTROL = /[\s\u0000-\u001f\u007f-\u009f]/

const downloadsBody = () => ({ apps: downloads.map((a) => ({ ...a })) })

function downloadUrlProblem(raw: string): string {
  if (raw === '') return '下载地址必填'
  if (runes(raw) > 500) return '下载地址最多 500 个字符'
  if (URL_SPACE_OR_CONTROL.test(raw)) return '下载地址不能含空格、换行或控制字符'
  let u: URL
  try {
    u = new URL(raw)
  } catch {
    return '下载地址格式不对，要写成 https://… 的完整网址'
  }
  if (u.hostname === '') return '下载地址格式不对，要写成 https://… 的完整网址'
  if (u.protocol !== 'https:') return '下载地址要以 https:// 开头'
  if (u.username !== '' || u.password !== '') return '下载地址不能带用户名或密码'
  return ''
}

function validateDownloads(apps: MockDownloadApp[]): Record<string, string> {
  const fields: Record<string, string> = {}
  if (apps.length > 24) fields.apps = '下载地址最多 24 条'
  const seen = new Set<string>()
  apps.forEach((a, i) => {
    const key = (f: string) => `apps.${i}.${f}`
    if (!DOWNLOAD_PLATFORMS.includes(a.platform)) fields[key('platform')] = '系统要选 iPhone / iPad、安卓、Mac、Windows 之一'
    if (a.name === '') fields[key('name')] = 'App 名称必填'
    else if (runes(a.name) > 40) fields[key('name')] = 'App 名称最多 40 个字'
    else if (LINE_CONTROL.test(a.name)) fields[key('name')] = 'App 名称不能包含换行或控制字符'
    const urlMsg = downloadUrlProblem(a.url)
    if (urlMsg) fields[key('url')] = urlMsg
    const dup = `${a.platform}\u0000${a.name.toLowerCase()}`
    if (a.name !== '' && seen.has(dup) && !fields[key('name')]) fields[key('name')] = '同一个系统下这个 App 已经有一条了'
    seen.add(dup)
  })
  return fields
}

// ---------------------------------------------------------------------------
// 路由
// ---------------------------------------------------------------------------
const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)

export const content: MockModule = {
  routes: {
    'GET /v1/announcements': (ctx) => {
      promoteDue()
      const ts = (a: Ann) => new Date(a.published_at ?? a.created_at).getTime()
      const list = [...anns].sort((a, b) => Number(b.pinned) - Number(a.pinned) || ts(b) - ts(a))
      ctx.send(200, { announcements: list.map(annJson), plans: PLANS, user_groups: GROUPS })
    },
    'POST /v1/announcements': async (ctx) => {
      await ctx.idempotent('announcement_save', () => saveAnn(ctx, null))
    },
    'POST /v1/announcements/:id/withdraw': async (ctx) => {
      await ctx.idempotent('announcement_withdraw', () => withdrawAnn(ctx, ctx.params.id!))
    },
    'POST /v1/announcements/:id': async (ctx) => {
      await ctx.idempotent('announcement_save', () => saveAnn(ctx, ctx.params.id!))
    },

    'GET /v1/content-pages': (ctx) => {
      const kind = ctx.query.get('kind') ?? ''
      const status = ctx.query.get('status') ?? ''
      const q = (ctx.query.get('q') ?? '').trim().toLowerCase()
      let limit = Number.parseInt(ctx.query.get('limit') ?? '', 10)
      if (!(limit > 0 && limit <= 500)) limit = 200
      const rows = pages
        .filter((p) => (!kind || p.kind === kind) && (!status || p.status === status) && (!q || p.slug.includes(q) || p.title.toLowerCase().includes(q)))
        .sort((a, b) => a.slug.localeCompare(b.slug) || b.version - a.version)
        .slice(0, limit)
      ctx.send(200, { pages: rows.map((r) => pageJson(r, { body: false, author: true })) })
    },
    'GET /v1/content-pages/:id': (ctx) => {
      const row = UUID.test(ctx.params.id!) ? pages.find((p) => p.id === ctx.params.id!.toLowerCase()) : undefined
      if (!row) return reply(ctx, notFound())
      ctx.send(200, { page: pageJson(row, { body: true, author: false }) })
    },
    'POST /v1/content-pages': async (ctx) => {
      await ctx.idempotent('content_page_version_create', () => publishPage(ctx))
    },
    'POST /v1/content-pages/:id/archive': async (ctx) => {
      await ctx.idempotent('content_page_archive', () => archivePage(ctx, ctx.params.id!))
    },

    'GET /v1/themes': (ctx) => {
      ctx.send(200, { themes })
    },
    'POST /v1/themes': async (ctx) => {
      await ctx.idempotent('appearance_theme_save', () => saveTheme(ctx))
    },
    // 激活与删除：无幂等（router_appearance.go）；处理器不读请求体
    'POST /v1/themes/:code/activate': (ctx) => {
      const target = themes.find((t) => t.code === ctx.params.code)
      if (!target) return reply(ctx, err(404, 'not_found', '主题不存在'))
      for (const t of themes) t.is_active = t === target
      shareAppearance()
      ctx.send(200, { activated: true })
    },
    'DELETE /v1/themes/:code': (ctx) => {
      const i = themes.findIndex((t) => t.code === ctx.params.code && !t.is_builtin && !t.is_active)
      if (i < 0) return reply(ctx, err(422, 'validation_failed', '删不掉：内置主题和正在生效的主题都不能删'))
      themes.splice(i, 1)
      ctx.send(200, { deleted: true })
    },
    'GET /v1/slots': (ctx) => {
      ctx.send(200, { slots: SLOT_CATALOG.map(([key, label, where]) => ({ key, label, where, content: '', enabled: false, ...savedSlots.get(key) })) })
    },
    'POST /v1/slots/:key': async (ctx) => {
      await ctx.idempotent('appearance_slot_save', async () => {
        const decoded = await decode(ctx, { content: 'string', enabled: 'boolean' })
        if (!decoded.ok) return decoded.result
        const body = decoded.body
        const key = ctx.params.key!
        if (!SLOT_CATALOG.some(([k]) => k === key)) return invalid({ key: '未知的插槽位' })
        const { clean, dropped } = sanitize(str(body.content))
        if (new TextEncoder().encode(clean).length > 32768) return invalid({ content: '内容超过 32KB，请精简' })
        savedSlots.set(key, { content: clean, enabled: body.enabled === true, updated_at: stamp() })
        return { status: 200, body: { saved: true, dropped } }
      })
    },

    'GET /v1/settings/domains': (ctx) => {
      ctx.send(200, domainsView())
    },
    'POST /v1/settings/domains': async (ctx) => {
      const decoded = await decode(ctx, { node_url: 'string', transport_order: 'strings' })
      if (!decoded.ok) return reply(ctx, decoded.result)
      // 与后端同口径：两项一起给时先都校验，一项不合规两项都不写，字段错误标在请求的字段名上
      const raw = typeof decoded.body.node_url === 'string' ? decoded.body.node_url.trim() : undefined
      const fields: Record<string, string> = {}
      if (raw !== undefined && raw !== '' && !/^https:\/\/[a-z0-9.-]+(:\d+)?\/?$/i.test(raw)) fields.node_url = '请填写完整的地址，如 https://panel.example.com，不带路径和查询串'
      const problem = decoded.body.transport_order != null ? transportOrderProblem(decoded.body.transport_order) : ''
      if (problem) fields.transport_order = problem
      if (Object.keys(fields).length) return reply(ctx, invalid(fields))
      if (raw !== undefined) nodeURL = raw.replace(/\/$/, '').toLowerCase()
      if (decoded.body.transport_order != null) transportOrder = strs(decoded.body.transport_order).map((t) => t.trim().toLowerCase())
      ctx.send(200, domainsView())
    },

    'GET /v1/settings/site': (ctx) => {
      ctx.send(200, {
        name: siteName,
        timezone: siteTimezone,
        seo_keywords: siteSeoKeywords,
        seo_description: siteSeoDescription,
        allow_indexing: siteAllowIndexing,
        url: siteURL,
        url_fallback: SITE_URL_FALLBACK,
      })
    },
    'POST /v1/settings/site': async (ctx) => {
      const decoded = await decode(ctx, {
        name: 'string',
        timezone: 'string',
        seo_keywords: 'string',
        seo_description: 'string',
        allow_indexing: 'boolean',
        url: 'string',
      })
      if (!decoded.ok) return reply(ctx, decoded.result)
      const body = decoded.body
      const fields: Record<string, string> = {}
      let nextName = siteName
      let nextTimezone = siteTimezone
      let nextSeoKeywords = siteSeoKeywords
      let nextSeoDescription = siteSeoDescription
      let nextAllowIndexing = siteAllowIndexing
      let nextURL = siteURL

      // 主域名在事务外先校验、核对连通（Go 的 prepareSiteURL），不过就整次不写
      if ('url' in body && body.url !== null) {
        const r = normalizeSiteURL(str(body.url))
        if ('error' in r) return reply(ctx, invalid({ url: r.error }))
        nextURL = r.url
      }

      if ('name' in body && body.name !== null) {
        const name = str(body.name).trim()
        if (!name) fields.name = '站点名必填'
        else if (runes(name) > 40) fields.name = '站点名最多 40 个字'
        else nextName = name
      }

      if ('timezone' in body && body.timezone !== null) {
        const tz = str(body.timezone)
        if (!validTimezone(tz)) fields.timezone = '不是有效的时区'
        else nextTimezone = tz
      }

      if ('seo_keywords' in body && body.seo_keywords !== null) {
        const kw = str(body.seo_keywords).trim()
        if (runes(kw) > 200) fields.seo_keywords = '关键词最多 200 个字'
        else if (SEO_CONTROL.test(kw)) fields.seo_keywords = '关键词不能包含换行或控制字符'
        else nextSeoKeywords = kw
      }

      if ('seo_description' in body && body.seo_description !== null) {
        const desc = str(body.seo_description).trim()
        if (runes(desc) > 160) fields.seo_description = '站点描述最多 160 个字'
        else if (SEO_CONTROL.test(desc)) fields.seo_description = '站点描述不能包含换行或控制字符'
        else nextSeoDescription = desc
      }

      if ('allow_indexing' in body && body.allow_indexing !== null) {
        nextAllowIndexing = body.allow_indexing === true
      }

      if (Object.keys(fields).length > 0) return reply(ctx, invalid(fields))

      if (nextName !== siteName) {
        siteName = nextName
        shareSiteName(siteName)
      }
      siteTimezone = nextTimezone
      siteSeoKeywords = nextSeoKeywords
      siteSeoDescription = nextSeoDescription
      siteAllowIndexing = nextAllowIndexing
      siteURL = nextURL

      ctx.send(200, {
        name: siteName,
        timezone: siteTimezone,
        seo_keywords: siteSeoKeywords,
        seo_description: siteSeoDescription,
        allow_indexing: siteAllowIndexing,
        url: siteURL,
        url_fallback: SITE_URL_FALLBACK,
      })
    },

    'GET /v1/settings/home': (ctx) => ctx.send(200, homeBody()),
    'POST /v1/settings/home': async (ctx) => {
      const decoded = await decode(ctx, { enabled: 'boolean', intro: 'string', faq: 'array' })
      if (!decoded.ok) return reply(ctx, decoded.result)
      const body = decoded.body
      const fields: Record<string, string> = {}
      let nextEnabled = homeEnabled
      let nextIntro = homeIntro
      let nextFaq = homeFaq

      if ('enabled' in body && body.enabled !== null) {
        nextEnabled = body.enabled === true
      }

      if ('intro' in body && body.intro !== null) {
        const intro = normalizeMultiline(str(body.intro))
        if (runes(intro) > 500) fields.intro = '介绍最多 500 个字'
        else if (HOME_CONTROL.test(intro)) fields.intro = '介绍不能包含控制字符'
        else nextIntro = intro
      }

      if ('faq' in body && body.faq !== null) {
        const raw = body.faq as unknown[]
        if (raw.length > 20) fields.faq = '常见问题最多 20 条'
        else {
          const parsed: Array<{ q: string; a: string }> = []
          let faqShapeBad = false
          for (let i = 0; i < raw.length; i++) {
            const item = raw[i]
            if (!isObject(item)) {
              faqShapeBad = true
              break
            }
            const keys = Object.keys(item)
            if (keys.length !== 2 || !keys.includes('q') || !keys.includes('a')) {
              faqShapeBad = true
              break
            }
            if (typeof item.q !== 'string' || typeof item.a !== 'string') {
              faqShapeBad = true
              break
            }
            parsed.push({ q: item.q, a: item.a })
          }
          if (faqShapeBad) return reply(ctx, err(400, 'bad_request', '字段 "faq" 类型不正确'))
          if (!fields.faq) {
            const normalized: Array<{ q: string; a: string }> = []
            for (let i = 0; i < parsed.length; i++) {
              const q = parsed[i]!.q.trim()
              const a = normalizeMultiline(parsed[i]!.a)
              if (!q) fields[`faq.${i}.q`] = '问题必填'
              else if (runes(q) > 100) fields[`faq.${i}.q`] = '问题最多 100 个字'
              else if (LINE_CONTROL.test(q)) fields[`faq.${i}.q`] = '问题不能包含换行或控制字符'
              if (!a) fields[`faq.${i}.a`] = '回答必填'
              else if (runes(a) > 500) fields[`faq.${i}.a`] = '回答最多 500 个字'
              else if (HOME_CONTROL.test(a)) fields[`faq.${i}.a`] = '回答不能包含控制字符'
              normalized.push({ q, a })
            }
            if (Object.keys(fields).length === 0) nextFaq = normalized
          }
        }
      }

      if (Object.keys(fields).length > 0) return reply(ctx, invalid(fields))

      homeEnabled = nextEnabled
      homeIntro = nextIntro
      homeFaq = nextFaq
      ctx.send(200, homeBody())
    },

    'GET /v1/settings/downloads': (ctx) => ctx.send(200, downloadsBody()),
    'POST /v1/settings/downloads': async (ctx) => {
      const decoded = await decode(ctx, { apps: 'array' })
      if (!decoded.ok) return reply(ctx, decoded.result)
      const raw = decoded.body.apps
      if (raw === undefined || raw === null) return reply(ctx, invalid({ apps: '请提交完整的下载地址列表（没有就给空列表）' }))
      const next: MockDownloadApp[] = []
      for (const item of raw as unknown[]) {
        if (!isObject(item)) return reply(ctx, err(400, 'bad_request', '字段 "apps" 类型不正确'))
        const unknown = Object.keys(item).find((k) => k !== 'platform' && k !== 'name' && k !== 'url')
        if (unknown) return reply(ctx, err(400, 'bad_request', `请求体包含未知字段 "${unknown}"`))
        if ([item.platform, item.name, item.url].some((v) => v !== undefined && typeof v !== 'string')) {
          return reply(ctx, err(400, 'bad_request', '字段 "apps" 类型不正确'))
        }
        next.push({ platform: str(item.platform).trim(), name: str(item.name).trim(), url: str(item.url).trim() })
      }
      const fields = validateDownloads(next)
      if (Object.keys(fields).length > 0) return reply(ctx, invalid(fields))
      downloads = next
      ctx.send(200, downloadsBody())
    },
  },
}
