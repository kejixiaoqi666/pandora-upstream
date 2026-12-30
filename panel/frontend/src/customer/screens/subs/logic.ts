import { isApiError } from '../../../core/api-error'
import { failureText } from '../../../core/error-ref'
import { gb } from '../common/catalog'
import { isLive, type Subscription } from '../common/subscriptions'

/** 换新链接超限（429「操作太频繁，请 9 分钟后再试」）→「刚换过，9 分钟后才能再换」 */
export function rotateWaitText(error: unknown): string | null {
  if (!isApiError(error, 'rate_limited')) return null
  const m = /(\d+)\s*分钟/.exec(error.message)
  return m ? `刚换过，${m[1]} 分钟后才能再换` : '刚换过，稍后才能再换'
}

/** 起名的叫法（卡上的按钮、「这一份」那一行、弹层标题同一个，用户端不叫「备注」）：没起过「起名字」，起过「改名字」 */
export const nameAction = (sub: Pick<Subscription, 'label'>) => (sub.label ? '改名字' : '起名字')

/** 改名失败落到输入框下：422 的 fields.label 优先；其余按写失败口径（5xx 带排障编号） */
export function renameError(error: unknown): string {
  if (isApiError(error) && error.fields?.label && error.status === 422) return error.fields.label
  return failureText(error, '没改成，请稍后再试')
}

// ---------------------------------------------------------------------------
// 「流量」组的 7 天用量图（展示稿 .uc-*）：取按日用量接口（与「节点和每天用量」同一查询）的最后 7 天。
// 接口按切日时区把本期每天补 0、最后一天是今天；本期不足 7 天时只有这几天，图上靠右放、今天总在最右。
// ---------------------------------------------------------------------------
const WEEKDAY = '日一二三四五六'

export interface WeekDay {
  date: string
  bytes: number
  /** 柱下标签：「一」…「日」，最后一天「今天」 */
  label: string
  today: boolean
  /** 柱高：相对这几天里最多的一天，0–1 */
  ratio: number
}

export interface WeekUsage {
  days: WeekDay[]
  total: number
  avg: number
  /** 日均虚线的高度，与柱高同一口径 */
  avgRatio: number
}

export function weekUsage(days: ReadonlyArray<{ date: string; bytes: number }>): WeekUsage | null {
  const last = days.slice(-7)
  if (last.length === 0) return null
  const total = last.reduce((s, d) => s + Math.max(0, d.bytes), 0)
  const avg = total / last.length
  const max = Math.max(0, ...last.map((d) => d.bytes))
  const ratio = (b: number) => (max > 0 ? Math.max(0, b) / max : 0)
  return {
    days: last.map((d, i) => ({
      date: d.date,
      bytes: Math.max(0, d.bytes),
      label: i === last.length - 1 ? '今天' : (WEEKDAY[new Date(`${d.date}T00:00:00Z`).getUTCDay()] ?? ''),
      today: i === last.length - 1,
      ratio: ratio(d.bytes),
    })),
    total,
    avg,
    avgRatio: ratio(avg),
  }
}

/** 用量图上的数：「8.6G」「320M」，一点没用写「0」 */
export const usageAmount = (bytes: number): string => (bytes <= 0 ? '0' : gb(bytes))

/**
 * 「再买一份」页「只是自己多一台设备？」说的是哪一份：入口带来的 ?c=（我的套餐当前选中的那份）还在用就是它，
 * 没带、或那份已经不在用（过期的不能添加到新设备）时退回第一份在用的
 */
export function deviceTipSub(held: readonly Subscription[], c: string | null): Subscription | undefined {
  const chosen = c ? held.find((s) => s.id === c) : undefined
  return chosen && isLive(chosen) ? chosen : held.find(isLive)
}

/** 订阅链接暂停的提示（12-08）：没暂停为 null；只有长期未用（system）的能自己恢复 */
export function pausedNote(sub: Pick<Subscription, 'paused_by'>): { title: string; text: string; selfResume: boolean } | null {
  switch (sub.paused_by) {
    case 'system':
      return { title: '长期没用，链接已暂停', text: 'App 里更新不到节点；到期时间不变，恢复后马上能用。', selfResume: true }
    case 'reseller':
      return { title: '链接已被服务商暂停', text: 'App 里更新不到节点，请联系你的服务商恢复。', selfResume: false }
    case 'admin':
      return { title: '链接已暂停', text: 'App 里更新不到节点，请联系客服恢复。', selfResume: false }
    default:
      return null
  }
}

/** 按给定的 id 顺序排；顺序里没有的（刚买的一份）按原来的先后跟在后面，与后端 bySortPosition 同一规则 */
export function orderBy<T extends { id: string }>(list: readonly T[], ids: readonly string[]): T[] {
  const at = new Map(ids.map((id, i) => [id, i]))
  return [...list].sort((a, b) => (at.get(a.id) ?? ids.length) - (at.get(b.id) ?? ids.length))
}

/** 把一份挪到第 to 个；本来就在那里、或超出两头时为 null */
export function movedTo(ids: readonly string[], id: string, to: number): string[] | null {
  const from = ids.indexOf(id)
  if (from < 0 || to < 0 || to >= ids.length || to === from) return null
  const out = ids.filter((x) => x !== id)
  out.splice(to, 0, id)
  return out
}
