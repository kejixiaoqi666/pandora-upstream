// 后台假后端：公告（从 content.ts 拆出）

import { randomUUID } from 'node:crypto'
import type { MockContext, MockResult } from '../types.ts'
import { mockNow, mockDate } from '../clock.ts'
import {
  GROUPS,
  PLANS,
  RFC3339,
  UUID,
  at,
  conflict,
  decode,
  err,
  invalid,
  normalizeIds,
  notFound,
  runes,
  str,
  strs,
} from './content-shared.ts'

// ---------------------------------------------------------------------------
// 公告（announce.go）
// ---------------------------------------------------------------------------
export interface Ann {
  id: string
  title: string
  body: string
  severity: string
  pinned: boolean
  status: 'draft' | 'scheduled' | 'published' | 'withdrawn'
  version: number
  planIds: string[]
  groupIds: string[]
  publish_at: string | null
  expires_at: string | null
  published_at: string | null
  created_at: string
}

const ann = (p: Partial<Ann> & Pick<Ann, 'title' | 'body' | 'status'>): Ann => ({
  id: randomUUID(),
  severity: 'info',
  pinned: false,
  version: 1,
  planIds: [],
  groupIds: [],
  publish_at: null,
  expires_at: null,
  published_at: null,
  created_at: at(-40),
  ...p,
})

export const anns: Ann[] = [
  ann({ title: '国庆期间节点扩容与维护时间表', body: '10 月 1 日至 7 日将新增香港、东京各 2 台服务器。\n\n维护窗口：每日 04:00–04:30，期间可能短暂断线。', status: 'published', pinned: true, severity: 'notice', publish_at: at(-2), published_at: at(-2), created_at: at(-3), version: 3 }),
  ann({ title: '新客户端 Hiddify 使用教程已上线', body: '在帮助中心「客户端教程」里查看。', status: 'published', publish_at: at(-9), published_at: at(-9), created_at: at(-9) }),
  ann({ title: '十月会员日：续费专业版赠送 50 GB', body: '10 月 10 日当天续费专业版，自动赠送 50 GB 流量包。', status: 'scheduled', severity: 'warning', planIds: [PLANS[1]!.id], groupIds: [GROUPS[0]!.id], publish_at: at(2, 3), expires_at: at(12), created_at: at(-1), version: 2 }),
  ann({ title: '专业版 v4 额度提升预告', body: '每周期流量从 500 GB 提升到 600 GB。', status: 'draft', planIds: [PLANS[1]!.id], created_at: at(-1, -5) }),
  ann({ title: '8 月支付宝通道波动说明', body: '已恢复，受影响的订单已自动补单。', status: 'withdrawn', severity: 'critical', publish_at: at(-43), published_at: at(-43), created_at: at(-43), version: 4 }),
]

/** 到点的定时公告转为已发布（notify 的 Service.PublishDueAnnouncements 在后端定时跑，这里在读列表时顺手做） */
export function promoteDue() {
  const now = mockNow()
  for (const a of anns) {
    if (a.status === 'scheduled' && a.publish_at && new Date(a.publish_at).getTime() <= now) {
      a.status = 'published'
      a.published_at = a.publish_at
      a.version++
    }
  }
}

export function annJson(a: Ann) {
  return {
    id: a.id,
    title: a.title,
    body: a.body,
    severity: a.severity,
    pinned: a.pinned,
    status: a.status,
    version: a.version,
    target_plan_ids: a.planIds,
    plan_targets: a.planIds.map((id) => {
      const p = PLANS.find((x) => x.id === id)
      return { id, name: p?.name ?? '不可用套餐', status: p?.status ?? 'missing' }
    }),
    target_user_group_ids: a.groupIds,
    user_group_targets: GROUPS.filter((g) => a.groupIds.includes(g.id)).sort((x, y) => x.name.localeCompare(y.name)),
    publish_at: a.publish_at,
    expires_at: a.expires_at,
    created_at: a.created_at,
  }
}

const ANN_SHAPE = { title: 'string', body: 'string', severity: 'string', pinned: 'boolean', target_plan_ids: 'strings', target_user_group_ids: 'strings', publish_at: 'string', expires_at: 'string', publish: 'boolean', expected_version: 'number' } as const

export async function saveAnn(ctx: MockContext, rawId: string | null): Promise<MockResult> {
  if (rawId !== null && !UUID.test(rawId)) return notFound()
  const decoded = await decode(ctx, ANN_SHAPE)
  if (!decoded.ok) return decoded.result
  const body = decoded.body
  const title = str(body.title).trim()
  const text = str(body.body).trim()
  let severity = str(body.severity)
  const expected = typeof body.expected_version === 'number' ? body.expected_version : 0
  const fields: Record<string, string> = {}
  if (runes(title) < 2 || runes(title) > 160) fields.title = '标题长度必须在 2 到 160 字之间'
  if (runes(text) < 2 || runes(text) > 20000) fields.body = '正文长度必须在 2 到 20000 字之间'
  if (severity === '') severity = 'info'
  else if (!['info', 'notice', 'warning', 'critical'].includes(severity)) fields.severity = '级别只能是 info / notice / warning / critical'
  if (rawId === null && expected !== 0) fields.expected_version = '新建公告的期望版本必须为 0'
  if (rawId !== null && expected <= 0) fields.expected_version = '编辑公告必须提交当前版本'
  if (Object.keys(fields).length > 0) return invalid(fields)

  const planIds = normalizeIds(strs(body.target_plan_ids))
  if (!planIds) return invalid({ target_plan_ids: '包含格式不正确的套餐 ID' })
  const groupIds = normalizeIds(strs(body.target_user_group_ids))
  if (!groupIds) return invalid({ target_user_group_ids: '包含格式不正确的用户组 ID' })
  const parseTime = (v: unknown) => {
    const s = str(v).trim()
    if (!s) return { ok: true as const, value: null }
    return RFC3339.test(s) ? { ok: true as const, value: new Date(s).toISOString() } : { ok: false as const }
  }
  const pub = parseTime(body.publish_at)
  const exp = parseTime(body.expires_at)
  if (!pub.ok || !exp.ok) return err(422, 'validation_failed', '时间必须是带时区的 RFC3339 格式')
  let publishAt = pub.value
  if (publishAt && exp.value && new Date(exp.value) <= new Date(publishAt)) return err(422, 'validation_failed', '下线时间必须晚于发布时间')

  let status: Ann['status'] = 'draft'
  let publishedAt: string | null = null
  if (body.publish === true) {
    const now = mockDate().toISOString()
    if (publishAt && new Date(publishAt).getTime() > mockNow()) status = 'scheduled'
    else {
      status = 'published'
      publishedAt = now
      publishAt ??= now
    }
  }
  if (planIds.some((id) => !PLANS.some((p) => p.id === id))) return invalid({ target_plan_ids: '包含不存在或不属于当前租户的套餐' })
  if (groupIds.some((id) => !GROUPS.some((g) => g.id === id))) return invalid({ target_user_group_ids: '包含不存在或不属于当前租户的用户组' })

  const patch = { title, body: text, severity, pinned: body.pinned === true, planIds, groupIds, status, publish_at: publishAt, expires_at: exp.value }
  if (rawId === null) {
    const created = ann({ ...patch, published_at: publishedAt, created_at: mockDate().toISOString() })
    anns.unshift(created)
    return { status: 200, body: { id: created.id, status, version: created.version } }
  }
  const a = anns.find((x) => x.id === rawId.toLowerCase())
  if (!a) return notFound()
  if (a.version !== expected) return conflict('公告已被其他管理员修改，请刷新后重试')
  if (a.status === 'withdrawn') return conflict('已撤回公告不可重新编辑，请新建公告')
  if (a.status === 'published' && status !== 'published') return conflict('已发布公告只能保持发布状态；如需下线请使用撤回')
  if (!(status === 'published' && a.status === 'published' && a.published_at)) a.published_at = publishedAt
  Object.assign(a, patch, { version: a.version + 1 })
  return { status: 200, body: { id: a.id, status, version: a.version } }
}

export async function withdrawAnn(ctx: MockContext, rawId: string): Promise<MockResult> {
  if (!UUID.test(rawId)) return notFound()
  const decoded = await decode(ctx, { expected_version: 'number' })
  if (!decoded.ok) return decoded.result
  const body = decoded.body
  const expected = typeof body.expected_version === 'number' ? body.expected_version : 0
  if (expected <= 0) return invalid({ expected_version: '撤回公告必须提交当前版本' })
  const a = anns.find((x) => x.id === rawId.toLowerCase())
  if (!a) return notFound()
  if (a.version !== expected) return conflict('公告已被其他管理员修改，请刷新后重试')
  if (a.status === 'withdrawn') return conflict('这条公告已经撤回过了')
  a.status = 'withdrawn'
  a.version++
  return { status: 200, body: { ok: true, version: a.version } }
}
