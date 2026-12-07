// 后台假后端：知识库（从 content.ts 拆出）

import { randomUUID } from 'node:crypto'
import type { MockContext, MockResult } from '../types.ts'
import { mockDate } from '../clock.ts'
import { RFC3339, UUID, at, conflict, decode, err, invalid, normalizeIds, notFound, runes, str, strs } from './content-shared.ts'

// ---------------------------------------------------------------------------
// 知识库（content/model Page）：每个版本一行
// ---------------------------------------------------------------------------
interface ContentRow {
  id: string
  slug: string
  kind: string
  category: string
  version: number
  title: string
  summary: string
  body: string
  target_plan_ids: string[]
  visibility: string
  status: 'draft' | 'published' | 'archived'
  review_due_at: string | null
  published_at: string | null
  created_at: string
  created_by: string | null
  created_by_name: string | null
}

const AUTHORS = [
  ['5f1c0a3e-1111-4c00-8000-000000000001', '周敏'],
  ['5f1c0a3e-1111-4c00-8000-000000000002', '林舟'],
  ['5f1c0a3e-1111-4c00-8000-000000000003', '唐一鸣'],
] as const

export const pages: ContentRow[] = []

/** 一篇文章的全部版本：versions 从旧到新写状态，最后一版的内容用 body */
function seedArticle(slug: string, kind: string, category: string, title: string, body: string, versions: ContentRow['status'][], extra: Partial<ContentRow> = {}) {
  versions.forEach((status, i) => {
    const [by, name] = AUTHORS[(i + slug.length) % AUTHORS.length]!
    const created = at(-(versions.length - i) * 17)
    pages.push({
      id: randomUUID(),
      slug,
      kind,
      category,
      version: i + 1,
      title: i === versions.length - 1 ? title : `${title}（旧稿）`,
      summary: '',
      body: i === versions.length - 1 ? body : `${body}\n\n（v${i + 1} 的旧内容）`,
      target_plan_ids: [],
      visibility: 'authenticated',
      status,
      review_due_at: null,
      published_at: status === 'draft' ? null : created,
      created_at: created,
      created_by: by,
      created_by_name: name,
      ...extra,
    })
  })
}

seedArticle('first-connect', 'kb_article', '快速上手', '三分钟完成首次连接', '# 三分钟完成首次连接\n\n1. 在「我的订阅」复制订阅地址\n2. 打开客户端，选择「从剪贴板导入」\n3. 选择延迟最低的节点', ['archived', 'archived', 'archived', 'archived', 'archived', 'published'])

seedArticle('clash-verge-rev', 'kb_article', '客户端教程', 'Clash Verge Rev（Windows / macOS）', '# Clash Verge Rev\n\n## 导入订阅\n\n配置 → 新建 → 类型选择 Remote，粘贴订阅地址。\n\n## 常见问题\n\n解析失败：请确认复制的是 Clash 格式链接。', ['archived', 'archived', 'published', 'draft'])

seedArticle('shadowrocket', 'kb_article', '客户端教程', 'Shadowrocket（iOS）', '# Shadowrocket\n\n在 App Store 外区账号下载后，点右上角加号粘贴订阅地址。', ['archived', 'archived', 'published'])

seedArticle('hiddify', 'kb_article', '客户端教程', 'Hiddify（Android）', '# Hiddify\n\n首页点「新建配置」→「从剪贴板添加」。', ['published'])

seedArticle('gift-card', 'kb_article', '账单与支付', '如何使用礼品卡', '# 礼品卡\n\n在「钱包」页输入卡码，先预览再兑换。', ['archived', 'published'])

seedArticle('refund-policy-old', 'kb_article', '账单与支付', '退款政策（旧）', '# 退款政策\n\n本政策已由新版服务条款取代。', ['published', 'archived', 'archived', 'archived', 'archived'])

seedArticle('router-setup', 'tutorial', '进阶', '在路由器上使用订阅', '# 路由器\n\nOpenWrt 安装 OpenClash 后导入 Clash 格式订阅。', ['published'])

seedArticle('terms-of-service', 'legal', '', '服务条款', '# 服务条款\n\n使用本服务即表示同意以下条款。', ['archived', 'published'])

const audienceKey = (r: Pick<ContentRow, 'target_plan_ids' | 'visibility'>) =>
  JSON.stringify([[...r.target_plan_ids].sort(), r.visibility])

/** Go 的 Page JSON：omitempty 字段为空时省略，列表不带正文，作者只在列表里 */
export function pageJson(r: ContentRow, opts: { body: boolean; author: boolean }) {
  const siblings = pages.filter((p) => p.slug === r.slug)
  const latest = Math.max(...siblings.map((p) => p.version))
  const newest = !siblings.some((p) => p.version > r.version && audienceKey(p) === audienceKey(r))
  return {
    id: r.id,
    slug: r.slug,
    kind: r.kind,
    ...(r.category ? { category: r.category } : {}),
    version: r.version,
    title: r.title,
    ...(r.summary ? { summary: r.summary } : {}),
    ...(opts.body && r.body ? { body: r.body } : {}),
    sanitizer_version: 'plain-v1',
    target_plan_ids: r.target_plan_ids,
    visibility: r.visibility,
    status: r.status,
    ...(r.review_due_at ? { review_due_at: r.review_due_at } : {}),
    ...(r.published_at ? { published_at: r.published_at } : {}),
    created_at: r.created_at,
    updated_at: r.created_at,
    latest_version: latest,
    ...(newest ? { is_latest_in_audience: true } : {}),
    ...(opts.author && r.created_by ? { created_by: r.created_by } : {}),
    ...(opts.author && r.created_by_name ? { created_by_name: r.created_by_name } : {}),
  }
}

const PAGE_SHAPE = {
  slug: 'string', kind: 'string', category: 'string', title: 'string', summary: 'string', body: 'string',
  target_plan_ids: 'strings',
  visibility: 'string', status: 'string', review_due_at: 'string', expected_latest_version: 'number',
} as const

const SLUG = /^[a-z0-9]+(?:-[a-z0-9]+)*$/

export async function publishPage(ctx: MockContext): Promise<MockResult> {
  const decoded = await decode(ctx, PAGE_SHAPE)
  if (!decoded.ok) return decoded.result
  const body = decoded.body
  if (body.review_due_at !== undefined && body.review_due_at !== null && !RFC3339.test(str(body.review_due_at))) return err(400, 'bad_request', '字段 "review_due_at" 不是合法时间')
  const t = (k: string) => str(body[k]).trim()
  const slug = t('slug').toLowerCase()
  const kind = t('kind') || 'kb_article'
  const visibility = t('visibility') || 'authenticated'
  const status = t('status') || 'draft'
  const fields: Record<string, string> = {}
  if (slug.length > 80 || !SLUG.test(slug)) fields.slug = '标识只能由小写字母、数字和单个连字符组成，最长 80 字符'
  if (!['page', 'kb_article', 'tutorial', 'legal'].includes(kind)) fields.kind = '类型必须是 page / kb_article / tutorial / legal'
  if (runes(t('category')) > 80) fields.category = '分类最长 80 字'
  if (runes(t('title')) < 2 || runes(t('title')) > 160) fields.title = '标题需在 2–160 字之间'
  if (runes(t('summary')) > 500) fields.summary = '摘要最长 500 字'
  if (runes(t('body')) < 10 || runes(t('body')) > 100000) fields.body = '正文需在 10–100000 字之间'
  if (visibility !== 'authenticated' && visibility !== 'internal') fields.visibility = '可见性必须是 authenticated / internal'
  if (status !== 'draft' && status !== 'published') fields.status = '状态必须是 draft / published'
  const planIds = normalizeIds(strs(body.target_plan_ids))
  if (!planIds) fields.target_plan_ids = '套餐 ID 格式不正确'
  if (Object.keys(fields).length > 0) return invalid(fields)

  const siblings = pages.filter((p) => p.slug === slug)
  const latest = siblings.length ? Math.max(...siblings.map((p) => p.version)) : 0
  const expected = typeof body.expected_latest_version === 'number' ? body.expected_latest_version : 0
  if (latest !== expected) return conflict('内容已产生新版本，请刷新后重试')
  const row: ContentRow = {
    id: randomUUID(),
    slug,
    kind,
    category: t('category'),
    version: latest + 1,
    title: t('title'),
    summary: t('summary'),
    body: t('body'),
    target_plan_ids: planIds!,
    visibility,
    status: status as ContentRow['status'],
    review_due_at: body.review_due_at ? new Date(str(body.review_due_at)).toISOString() : null,
    published_at: status === 'published' ? mockDate().toISOString() : null,
    created_at: mockDate().toISOString(),
    created_by: ctx.user.userId,
    created_by_name: ctx.user.displayName ?? ctx.user.email,
  }
  if (status === 'published') for (const p of siblings) if (p.status === 'published' && audienceKey(p) === audienceKey(row)) p.status = 'archived'
  pages.push(row)
  return { status: 201, body: { page: { id: row.id, slug: row.slug, version: row.version, status: row.status } } }
}

export async function archivePage(ctx: MockContext, rawId: string): Promise<MockResult> {
  const decoded = await decode(ctx, { expected_version: 'number' })
  if (!decoded.ok) return decoded.result
  const body = decoded.body
  const expected = typeof body.expected_version === 'number' ? body.expected_version : 0
  if (!UUID.test(rawId) || expected <= 0) return notFound()
  const row = pages.find((p) => p.id === rawId.toLowerCase())
  if (!row) return notFound()
  if (row.version !== expected) return conflict('内容版本已变化，请刷新后重试')
  const already = row.status === 'archived'
  row.status = 'archived'
  return { status: 200, body: { page: { id: row.id, version: row.version, status: 'archived', already_archived: already } } }
}
