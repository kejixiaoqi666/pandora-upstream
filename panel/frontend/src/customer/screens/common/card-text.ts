import { gbParts, throttleNote } from './catalog'
import { day, dayTime, daysLeft, gb, isLow, leftOf, moneyShort, perPeriod, resetsLeft } from './purchase'
import type { Subscription, SubscriptionLink } from './subscriptions'

// 我的套餐里一份的文字（样稿 v5 #p-subs 的主卡、切换条、「这一份」操作行）；只拼字，不取数

const HOUR_MS = 3_600_000
const DAY_MS = 86_400_000

/** 过期了（状态已翻成 expired，或过期扫描还没赶上、周期末已过）：链接暂停，续费后自动恢复；一次性永久不看哨兵日期 */
export function isExpiredNow(sub: Pick<Subscription, 'status' | 'current_period_end' | 'permanent'>, now: Date = new Date()): boolean {
  if (sub.permanent) return sub.status === 'expired'
  return sub.status === 'expired' || (sub.current_period_end !== null && new Date(sub.current_period_end).getTime() <= now.getTime())
}

interface ExpiryText {
  main: string
  /** 第二行：到期时刻 */
  sub: string
  tone: 'ok' | 'warn' | 'danger'
}

/**
 * 到期（主卡右上角的胶囊）：7 天以上「还剩 23 天」，7 天内「5 天后到期」（警示），
 * 最后 24 小时「还剩 6 小时」，过了「已过期 3 天」；第二行是精确到分钟的到期时刻。
 */
export function expiryText(
  sub: Pick<Subscription, 'status' | 'current_period_end' | 'permanent'>,
  now: Date = new Date(),
  /** 站点时区（useSiteTimeZone()）；缺省按浏览器 */
  timeZone?: string,
): ExpiryText {
  if (sub.permanent) return { main: '永久有效', sub: '', tone: 'ok' }
  if (!sub.current_period_end) return { main: '长期有效', sub: '', tone: 'ok' }
  const end = new Date(sub.current_period_end)
  const ms = end.getTime() - now.getTime()
  const at = dayTime(end, now, timeZone)
  if (ms <= 0 || sub.status === 'expired') {
    const n = Math.floor(Math.max(0, -ms) / DAY_MS)
    return { main: n >= 1 ? `已过期 ${n} 天` : '今天已过期', sub: `${at} 到期`, tone: 'danger' }
  }
  if (ms < DAY_MS) return { main: `还剩 ${Math.ceil(ms / HOUR_MS)} 小时`, sub: `${at} 到期`, tone: 'warn' }
  const days = Math.ceil(ms / DAY_MS)
  if (days <= 7) return { main: `${days} 天后到期`, sub: at, tone: 'warn' }
  return { main: `还剩 ${days} 天`, sub: `${at} 到期`, tone: 'ok' }
}

/** 近 24 小时的来源数超过设备上限：可能泄露（过期的不提示） */
export function leakSources(sub: Subscription, link: SubscriptionLink | undefined): number | null {
  if (!link || isExpiredNow(sub) || sub.device_limit === null) return null
  return link.distinct_sources_24h > sub.device_limit ? link.distinct_sources_24h : null
}

// ---------------------------------------------------------------------------
// 主卡（样稿 .hero）
// ---------------------------------------------------------------------------

/** 眉标（展示稿 .eyebrow）：有备注名时写「站点 · 套餐名」（标题是备注名），否则写套餐类型「站点 · 按时间 / 一次性」 */
export function eyebrowText(site: string, sub: Pick<Subscription, 'label' | 'plan_name' | 'plan_kind'>): string {
  if (sub.label) return `${site} · ${sub.plan_name}`
  return `${site} · ${sub.plan_kind === 'one_time' ? '一次性' : '按时间'}`
}

/** 贴纸上的名字（卡片标题，浏览器测试按它找卡片）：备注名，没有就是套餐名 */
export const titleOf = (sub: Pick<Subscription, 'label' | 'plan_name'>) => sub.label || sub.plan_name

/**
 * 套餐改了用量、这一份下个周期才切过去（P4，用户 10-21 定）：「下期起每期 200 GB」。
 * 只列和现在不同的项，几项不同用「，」连起来：「下期起每期 200 GB，5 台设备同时用，限速 50 Mbps」。
 * 一次性套餐不受新版本影响（服务端 next_usage 恒为 null），没有不同返回 null。
 */
export function nextUsageText(sub: Pick<Subscription, 'plan_kind' | 'usage' | 'next_usage' | 'quotas'>): string | null {
  const next = sub.next_usage
  if (!next || sub.plan_kind !== 'subscription') return null
  const parts: string[] = []
  if (next.traffic_bytes !== sub.usage.traffic_bytes) {
    // 按月重置的套餐没有 cycle 流量行，主行是 month 行：下个月起每月给，说「每月」
    const traffic = sub.quotas.filter((q) => q.metric === 'traffic.bytes')
    const every = traffic.length > 0 && traffic.every((q) => q.period === 'month') ? '每月' : '每期'
    parts.push(next.traffic_bytes === null ? `${every}不限流量` : `${every} ${gb(next.traffic_bytes)}`)
  }
  if (next.device_limit !== sub.usage.device_limit) {
    parts.push(next.device_limit === null ? '设备数不限' : `${next.device_limit} 台设备同时用`)
  }
  if (next.throttle_kbps !== sub.usage.throttle_kbps) {
    parts.push(throttleNote(next.throttle_kbps) ?? '不限速')
  }
  return parts.length ? `下期起${parts.join('，')}` : null
}

/** 右上角胶囊：过期写「已到期」，其余同 expiryText 的主句 */
export function pillText(sub: Pick<Subscription, 'status' | 'current_period_end' | 'permanent'>, now: Date = new Date(), timeZone?: string): string {
  return isExpiredNow(sub, now) ? '已到期' : expiryText(sub, now, timeZone).main
}

export interface HeroTraffic {
  /** 大数字：剩余流量拆成数和单位（「208」「GB」）；不限流量为 null */
  big: { value: string; unit: string } | null
  /** 进度条：剩余占比 0–1（样稿画的是剩余）；不限流量为 null */
  ratio: number | null
  used: string
  scope: string
  /** 总量（上限 + 送的）；不限流量为 null */
  total: string | null
  /** 送的流量「20G」；没有为 null */
  bonus: string | null
  /** 送的那句的尾巴：订阅套餐「本期有效」（送的只在本期有效），一次性为空串 */
  bonusNote: string
  /** 一次性套餐的说明「不清零，用完为止」；订阅套餐为空串 */
  tail: string
}

function trafficAmount(bytes: number) {
  if (bytes === 0) return { value: '0', unit: 'GB' }
  if (bytes < 1024 ** 2) return { value: '<1', unit: 'MB' }
  return gbParts(bytes)
}

function amountText(bytes: number) {
  const { value, unit } = trafficAmount(bytes)
  return `${value} ${unit}`
}

/** 主卡的流量：剩余 = 上限 + 送的 − 已用（leftOf）；订阅套餐的送流量注明「本期有效」 */
export function heroTraffic(sub: Pick<Subscription, 'plan_kind' | 'traffic_limit' | 'bonus_bytes' | 'traffic_used'>): HeroTraffic {
  const { left, total, used, bonus } = leftOf(sub)
  const once = sub.plan_kind === 'one_time'
  const base = {
    scope: once ? '剩余流量' : '本期剩余流量',
    used: amountText(used),
    bonus: bonus > 0 ? gb(bonus) : null,
    bonusNote: bonus > 0 && !once ? '本期有效' : '',
    tail: once ? '不清零，用完为止' : '',
  }
  if (left === null || total === null) return { ...base, big: null, ratio: null, total: null }
  const ratio = total > 0 ? left / total : 0
  return {
    ...base,
    big: trafficAmount(left),
    ratio,
    total: amountText(total),
  }
}

/**
 * 均速线：流量平均用到本期清零，现在该剩多少，也就是这一期时间还剩的占比 0–1（进度条画的是剩余，两者同一把尺）。
 * 填充越过线 = 用得省，没到线 = 用得快。起止取流量所在的配额行（同 Go trafficPeriod：cycle，按月重置的 month），不按到期日。
 * 一次性套餐（不清零，不用按时间匀着用）、不限流量、已到期、这一期已经过完（还没滚到下一期）的没有。
 */
export function trafficPace(
  sub: Pick<Subscription, 'status' | 'plan_kind' | 'permanent' | 'current_period_end' | 'quotas' | 'traffic_limit' | 'bonus_bytes'>,
  now: Date = new Date(),
): number | null {
  if (sub.plan_kind !== 'subscription' || sub.traffic_limit === null || sub.traffic_limit + sub.bonus_bytes <= 0 || isExpiredNow(sub, now)) return null
  const row = (period: string) => sub.quotas.find((q) => q.metric === 'traffic.bytes' && q.period === period)
  const quota = row('cycle') ?? row('month')
  if (!quota?.period_end) return null
  const start = new Date(quota.period_start).getTime()
  const end = new Date(quota.period_end).getTime()
  const t = now.getTime()
  if (!(start < end) || t >= end) return null
  return Math.min(1, (end - t) / (end - start))
}

/** 主卡底下那行灰字：「11月27日 16:03 到期 · 3 / 5 台设备在线」；永久「没有到期日 · …」；不限台数「3 台设备在线 · 不限台数」 */
export function metaLine(sub: Pick<Subscription, 'permanent' | 'current_period_end' | 'online_devices' | 'device_limit'>, now: Date = new Date(), timeZone?: string): string {
  const when = sub.permanent ? '没有到期日' : sub.current_period_end ? `${dayTime(sub.current_period_end, now, timeZone)} 到期` : '长期有效'
  const devices = sub.device_limit === null ? `${sub.online_devices} 台设备在线 · 不限台数` : `${sub.online_devices} / ${sub.device_limit} 台设备在线`
  return `${when} · ${devices}`
}

/** 已到期的大字（样稿 .gone）：「10月2日到期了」 */
export function goneText(sub: Pick<Subscription, 'current_period_end'>, now: Date = new Date(), timeZone?: string): string {
  return sub.current_period_end ? `${day(sub.current_period_end, now, timeZone)}到期了` : '已经到期了'
}

/** 订阅套餐本期流量不够时马上能恢复的办法，按先后取第一个有的：重置本期流量、加油包、换更大的；都没有为 null */
export type QuickFix = 'reset' | 'boost' | 'change'

export function quickFix(sub: Subscription, now: Date = new Date()): QuickFix | null {
  if (sub.plan_kind !== 'subscription') return null
  if (resetRow(sub, now)?.open) return 'reset'
  if (boostRow(sub, now)) return 'boost'
  return sub.changeable ? 'change' : null
}

const FIX_WORD: Readonly<Record<QuickFix, string>> = { reset: '重置本期流量', boost: '加个加油包', change: '换更大的套餐' }

/**
 * 流量快用完的就地提示（样稿 .low-tip）：已用过 80%（isLow）才有，过期、不限流量的没有。
 * 「到下一期恢复」只在下一次清零（next_reset_at）早于到期日时成立。最后一期续费不能马上恢复：
 * 续上的新一期从原到期日才开始（12-23 走查第 2 条，付了钱照样断网到期末），所以先说马上能恢复的办法（quickFix），
 * 续费只说新流量哪天有；不能续的不提续费。
 */
export function lowTip(sub: Subscription, now: Date = new Date(), timeZone?: string): { title: string; text: string } | null {
  if (isExpiredNow(sub, now) || !isLow(sub)) return null
  const out = leftOf(sub).left === 0
  let recover = ''
  if (sub.plan_kind === 'subscription') {
    const nextInPeriod = sub.next_reset_at !== null && sub.current_period_end !== null && new Date(sub.next_reset_at) < new Date(sub.current_period_end)
    const fix = quickFix(sub, now)
    const renewDay = sub.renewable && sub.current_period_end ? day(sub.current_period_end, now, timeZone) : null
    if (nextInPeriod) recover = '到下一期恢复'
    else if (fix) recover = `${FIX_WORD[fix]}马上就能用${out && renewDay ? `；续费的新一期 ${renewDay} 才开始` : ''}`
    else if (renewDay) recover = `续费后 ${renewDay} 起恢复`
  }
  const scope = sub.plan_kind === 'one_time' ? '' : '本期'
  if (out) return { title: `${scope}流量已用完`, text: `节点已经停了${recover ? `，${recover}` : ''}` }
  return { title: '流量快用完了', text: `用完后节点会暂停${recover ? `，${recover}` : ''}` }
}

/**
 * 主卡的续费按钮：生效中「续费 · 到 12月27日」；已到期「续费，恢复使用 · ¥59/月」，
 * 续费价那档已下架或拿不到时写「续费，恢复使用 · 续到 …」（确认页会默认别的档，按钮价对不上）。
 * 能不能续只看 renewable；原来那档下架或没记录（如迁移来的订阅）时 renew_until 为空，只写「续费」，确认页照样列在售的各档。
 */
export function renewText(sub: Subscription, now: Date = new Date(), timeZone?: string): string | null {
  if (!sub.renewable) return null
  if (!isExpiredNow(sub, now)) return sub.renew_until === null ? '续费' : `续费 · 到 ${day(sub.renew_until, now, timeZone)}`
  const p = sub.renewal_price
  if (p?.available && p.billing_interval !== 'one_time') return `续费，恢复使用 · ${moneyShort(p.unit_amount)}${perPeriod(p.billing_interval, p.interval_count)}`
  return sub.renew_until === null ? '续费，恢复使用' : `续费，恢复使用 · 续到 ${day(sub.renew_until, now, timeZone)}`
}

/** 订阅套餐生效中但不再续费（归档、关了续费）：到期后结束，给「换个套餐」的出路 */
export function noRenewNote(sub: Subscription, now: Date = new Date()): string | null {
  return sub.plan_kind === 'subscription' && !isExpiredNow(sub, now) && !sub.renewable ? '这个套餐不再续费，到期后结束，可以换个套餐。' : null
}

/**
 * 已到期主卡的说明（note）与「链接」行的小字（link）：按卡上真有的那个恢复按钮说，先后同按钮——
 * 续费 → 再买同款叠加 → 换个套餐（三种都不换链接）；都没有时只剩「另买一份」，那是新链接（12-23 走查第 3 条）。
 */
export function goneHelp(sub: Pick<Subscription, 'renewable' | 'plan_kind' | 'stackable' | 'changeable'>): { note: string; link: string } {
  // 一次性本来就不能续，只有订阅套餐才说「不再续费」
  const why = sub.plan_kind === 'subscription' ? '这个套餐不再续费，' : ''
  const keep = (how: string, short: string) => ({ note: `节点已经停了。${how}链接不变，App 里更新一次就能接着用。`, link: `${short}后照旧能用，不用重新添加` })
  if (sub.renewable) return keep('续费后', '续费')
  if (sub.plan_kind === 'one_time' && sub.stackable) return keep('再买同款叠加上去，', '叠加')
  if (sub.changeable) return keep(`${why}换个套餐后`, '换套餐')
  return { note: `节点已经停了。${why}另买一份会是新链接，要在 App 里重新添加。`, link: '这条链接不会再恢复，另买一份要重新添加' }
}

// ---------------------------------------------------------------------------
// 多份切换条（样稿 .copies .cp）
// ---------------------------------------------------------------------------

/**
 * 切换条上每份的小字：「剩 208G · 42 天」「剩 63G · 永久」。要处理的那份（warn，橙色）直接写出是什么事：
 * 「已到期」「链接已暂停」「流量用完 · 42 天」「只剩 12G · 42 天」。
 */
export function copyTabText(sub: Subscription, now: Date = new Date()): { text: string; warn: boolean } {
  if (isExpiredNow(sub, now)) return { text: '已到期', warn: true }
  if (sub.paused_by) return { text: '链接已暂停', warn: true }
  const { left } = leftOf(sub)
  const warn = isLow(sub)
  // 「剩」一个字说清两样都是剩下的（12-05：一眼看懂）
  const traffic = left === null ? '剩 不限流量' : left === 0 ? '流量用完' : `${warn ? '只剩' : '剩'} ${gb(left)}`
  const d = daysLeft(sub.current_period_end, now)
  return { text: `${traffic} · ${sub.permanent ? '永久' : d === null ? '长期' : `${d} 天`}`, warn }
}

// ---------------------------------------------------------------------------
// 「这一份」操作行（样稿 .rows）
// ---------------------------------------------------------------------------

export interface BoostRowText {
  title: string
  sub: string
  /** 价签「¥5 起」 */
  price: string
}

/** 「流量加油包」行：只有订阅套餐、生效中、限流量、套餐配了档位的才有；价签取最便宜一档 */
export function boostRow(sub: Subscription, now: Date = new Date()): BoostRowText | null {
  if (sub.plan_kind !== 'subscription' || sub.boosts.length === 0 || isExpiredNow(sub, now)) return null
  if (leftOf(sub).total === null) return null
  const cheapest = sub.boosts.reduce((a, b) => (b.price < a.price ? b : a))
  return { title: '流量加油包', sub: '只在本期有效', price: `${moneyShort(cheapest.price)} 起` }
}

export interface ResetRowText {
  title: string
  sub: string
  /** 价签「¥15」 */
  price: string
  /** 次数用完时不能点 */
  open: boolean
}

/**
 * 「重置本期流量」行：没开付费重置、已到期或不限流量时没有这一行。重置只把已用清零，送的流量保留，
 * 所以「马上能用满」写上限 + 送的（leftOf 的 total）。
 */
export function resetRow(sub: Subscription, now: Date = new Date()): ResetRowText | null {
  if (sub.reset_price === null || isExpiredNow(sub, now)) return null
  const { total } = leftOf(sub)
  if (total === null) return null
  const once = sub.plan_kind === 'one_time'
  const scope = once ? '有效期内' : '本期'
  const left = resetsLeft(sub)
  const title = once ? '重置流量' : '重置本期流量'
  const price = moneyShort(sub.reset_price)
  if (left === 0) return { title, sub: `${scope}的 ${sub.reset_limit} 次已用完`, price, open: false }
  const times = left === null || left === Number.POSITIVE_INFINITY ? '' : ` · ${scope}还能买 ${left} 次`
  return { title, sub: `已用的清零，马上能用满 ${gb(total)}${times}`, price, open: true }
}
