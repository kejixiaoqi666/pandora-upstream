import type { MockContext, MockModule } from '../types.ts'
import { gate, scenario } from './fixtures.ts'
import { mockNow } from '../clock.ts'

interface Article {
  slug: string
  kind: 'page' | 'kb_article' | 'tutorial' | 'legal'
  category: string
  version: number
  title: string
  summary: string
  body: string
  daysAgo: number
}

const SLUG = /^[a-z0-9]+(-[a-z0-9]+)*$/

const ARTICLES: readonly Article[] = [
  {
    slug: 'first-connection',
    kind: 'kb_article',
    category: '快速上手',
    version: 3,
    title: '三分钟完成首次连接',
    summary: '复制链接或一键添加，测速后选择节点。',
    body: '在「我的套餐」页面复制链接，或直接点击对应 App 的一键添加按钮。\n\n## 选择节点\n打开 App 后先测速，选择延迟最低的节点。\n倍率大于 1 的节点会按倍率计流量。\n\n## 遇到问题\n若连接失败，请先更新链接，再尝试切换协议不同的节点。',
    daysAgo: 3,
  },
  {
    slug: 'clash-verge',
    kind: 'tutorial',
    category: 'App 教程',
    version: 1,
    title: 'Clash Verge Rev（Windows / macOS）',
    summary: '',
    body: '配置 → 新建 → 类型选择 Remote，粘贴链接。\n\n## 常见问题\n提示解析失败：请确认复制的是完整的链接，或使用「一键添加」。',
    daysAgo: 22,
  },
  {
    slug: 'shadowrocket',
    kind: 'tutorial',
    category: 'App 教程',
    version: 2,
    title: 'Shadowrocket（iOS）',
    summary: '',
    body: '点击右上角 ＋，类型选择 Subscribe，粘贴链接。',
    daysAgo: 41,
  },
  {
    slug: 'hiddify',
    kind: 'tutorial',
    category: 'App 教程',
    version: 1,
    title: 'Hiddify（Android）',
    summary: '',
    body: '打开 Hiddify，点击「新建配置 → 从剪贴板添加」。',
    daysAgo: 9,
  },
  {
    slug: 'gift-cards',
    kind: 'kb_article',
    category: '账单与支付',
    version: 1,
    title: '如何使用礼品卡',
    summary: '',
    body: '在「钱包」页点「兑换卡」输入卡号，先查询内容再确认兑换。余额卡直接入账，流量卡加到当前套餐本期的流量上，套餐卡立即延长你的套餐。',
    daysAgo: 56,
  },
  {
    slug: 'device-limit',
    kind: 'kb_article',
    category: '',
    version: 1,
    title: '同时在线设备数是怎么算的',
    summary: '按近 24 小时拉取链接的来源计算。',
    body: '',
    daysAgo: 70,
  },
  { slug: 'terms', kind: 'legal', category: '条款', version: 4, title: '服务条款', summary: '', body: '（法律文本不进帮助中心）', daysAgo: 100 },
]

function publishedAt(a: Article): string {
  return new Date(mockNow() - a.daysAgo * 86_400_000).toISOString()
}

function view(a: Article, withBody: boolean) {
  return {
    slug: a.slug,
    kind: a.kind,
    ...(a.category ? { category: a.category } : {}),
    version: a.version,
    title: a.title,
    ...(a.summary ? { summary: a.summary } : {}),
    ...(withBody && a.body ? { body: a.body } : {}),
    published_at: publishedAt(a),
  }
}

/** 可见性参数校验与过滤，照 content/service customer.go 的 visible 判定（只看 kind）；非法参数写好 422 并返回 null */
function visibleArticles(ctx: MockContext): Article[] | null {
  const kind = ctx.query.get('kind') ?? ''
  if (kind && !['page', 'kb_article', 'tutorial', 'legal'].includes(kind)) {
    ctx.fail(422, 'validation_failed', '请求参数校验未通过', { kind: '无效的内容类型' })
    return null
  }
  if (scenario() === 'empty') return []
  return ARTICLES.filter((a) => !kind || a.kind === kind)
}

export const help: MockModule = {
  routes: {
    'GET /v1/content/pages': async (ctx) => {
      if (!(await gate(ctx))) return
      const q = (ctx.query.get('q') ?? '').trim()
      if ([...q].length > 100) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { q: '搜索词最多 100 个字' })
      const list = visibleArticles(ctx)
      if (!list) return
      const needle = q.toLowerCase()
      const hits = list.filter((a) => !needle || `${a.title} ${a.summary} ${a.body}`.toLowerCase().includes(needle))
      hits.sort((a, b) => a.daysAgo - b.daysAgo)
      ctx.send(200, { pages: hits.slice(0, 200).map((a) => view(a, false)) })
    },
    'GET /v1/content/pages/:slug': async (ctx) => {
      if (!(await gate(ctx))) return
      const list = visibleArticles(ctx)
      if (!list) return
      const slug = ctx.params.slug!.trim().toLowerCase()
      const found = SLUG.test(slug) ? list.find((a) => a.slug === slug) : undefined
      if (!found) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      ctx.send(200, { page: view(found, true) })
    },
  },
}
