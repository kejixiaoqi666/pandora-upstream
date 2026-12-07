// 批量运营：工具栏的筛选、到期预设、导出与群发上限、批量生成的校验（12-07 从 logic.ts 拆出，只搬不改）

import { localDate } from '../../../core/format'
import { advBody, parseAdv, type AdvKey, type AdvState, type UserFilterBody } from './user-filter'

// ===========================================================================
// 批量运营：筛选与用户列表是同一套（filter JSON，条件在面板里），这里管工具栏的几项
// 「停用或封禁」在批量运营里也有一项，让列表的同名筛选能原样带过来；另外停用与封禁各一项；「已过期」是订阅态；批量运营不圈已注销，没有「已注销」
// ===========================================================================
// 「全部」是 Select 的 emptyOption（空串），不在表里
export const BULK_STATUS = [
  ['active', '正常'],
  ['disabled', '停用或封禁'],
  ['suspended', '已停用'],
  ['banned', '已封禁'],
  ['expired', '订阅已过期'],
] as const

export const BULK_EXPIRY = [
  ['7', '7 天内到期'],
  ['30', '30 天内到期'],
] as const

export type BulkStatus = (typeof BULK_STATUS)[number][0] | ''

export type BulkExpiry = (typeof BULK_EXPIRY)[number][0] | ''

export interface BulkForm {
  q: string
  status: BulkStatus
  group: string
  /** 更多筛选面板里的条件，与用户列表同一份 */
  adv: AdvState
}

/** 合成发给后端的 filter：只放有值的键（空串的 group_id 会被当成条件校验）；「订阅已过期」是 sub_state，不是账号状态 */
export function bulkFilter(f: BulkForm): UserFilterBody {
  const body: UserFilterBody = {}
  const text = f.q.trim()
  if (text) body.q = text
  if (f.group) body.group_id = f.group
  if (f.status === 'expired') body.sub_state = 'expired'
  else if (f.status === 'disabled') body.status = ['suspended', 'banned']
  else if (f.status) body.status = [f.status]
  return { ...body, ...advBody(f.adv) }
}

/** 批量运营页能认的地址状态值：与列表的 f 同名（all 与 deleted 不带过去；批量运营不圈已注销） */
const BULK_LINK_STATUS: readonly string[] = ['active', 'disabled', 'expired']

/** 从列表带过来的地址读出批量运营的初始筛选：键与列表一致（f、g、q 加高级筛选短键），不认识的值当没写 */
export function bulkFormFromQuery(query: URLSearchParams): BulkForm {
  const f = query.get('f') ?? ''
  return {
    q: query.get('q') ?? '',
    status: BULK_LINK_STATUS.includes(f) ? (f as BulkStatus) : '',
    group: query.get('g') ?? '',
    adv: parseAdv(query),
  }
}

/** 「N 天内到期」预设 → 高级筛选的到期起止（含当天）：从今天起算 N 天，今天算第一天；选「不限」清掉两端 */
export function expiryPreset(preset: BulkExpiry, today: Date): Partial<Record<AdvKey, string | undefined>> {
  if (!preset) return { ef: undefined, et: undefined }
  const last = new Date(today.getFullYear(), today.getMonth(), today.getDate() + Number(preset) - 1)
  return { ef: localDate(today), et: localDate(last) }
}

/** 当前到期起止恰好是某个预设时返回它，否则是空（不限或自定义，自定义的在条目里看得到） */
export function expiryOf(adv: AdvState, today: Date): BulkExpiry {
  const hit = BULK_EXPIRY.find(([key]) => {
    const p = expiryPreset(key, today)
    return adv.ef === p.ef && adv.et === p.et
  })
  return hit ? hit[0] : ''
}

/** 导出默认上限 10000（契约）；群发一次最多 20000 人（后端 422） */
export const EXPORT_MAX = 10_000

export const MAIL_MAX = 20_000

export interface GenerateForm {
  count: string
  prefix: string
  domain: string
  group: string
  reason: string
}

/** 「批量生成用户」折叠组要不要强制展开：有任务在跟进（进度、下载结果在里面），或表单有没过的校验，不能让它们藏在折叠里 */
export function generateForcedOpen(jobId: string | null, errors: Record<string, string>): boolean {
  return jobId !== null || Object.values(errors).some((message) => message !== '')
}

/** 与 identity/service normalizeGenerateInput 同一套规则（后端先 trim、转小写再校验），返回按字段的问题 */
export function generateProblems(f: GenerateForm): Record<string, string> {
  const out: Record<string, string> = {}
  const n = Number(f.count.trim())
  if (!Number.isInteger(n) || n < 1 || n > 500) out.count = '一次生成 1 到 500 个'
  if (!/^[a-z0-9-]{1,20}$/.test(f.prefix.trim().toLowerCase())) out.prefix = '只能用小写字母、数字和短横线，1 到 20 位'
  const domain = f.domain.trim().toLowerCase()
  if (domain.length < 4 || domain.length > 63 || !domain.includes('.') || !/^[a-z0-9.-]+$/.test(domain)) out.domain = '域名格式不正确，如 example.com'
  if ([...f.reason.trim()].length > 500) out.reason = '原因最多 500 个字'
  return out
}
