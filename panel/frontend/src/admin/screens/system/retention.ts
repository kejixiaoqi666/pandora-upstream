import type { Retention, RetentionItem, TableSizes } from './schemas'

/**
 * 各项的名字与说明，按后端 settings/service/retention.go 的 RetentionItems 同序；上下限与缺省由接口给，这里不另写。
 * 后端多出一项时页面照样显示（名字退回字段名），system.test 核对这里的键与假后端的项一致。
 */
export const RETENTION_LABELS: Record<string, { label: string; hint: string }> = {
  traffic_reports_days: { label: '流量上报留档', hint: '每台服务器每分钟一行，3 天后原文已清空，只用来防重复入账和看上报质量；有问题的上报另留满 31 天。节点断开超过 48 小时，最后一份没确认的上报不再重发，那段流量不计' },
  user_traffic_hourly_days: { label: '订阅在各节点的流量 · 按小时', hint: '更早的并成每天一行；流量排行在这之前只精确到天' },
  user_traffic_daily_days: { label: '订阅在各节点的流量 · 按天', hint: '更早的只剩每个订阅每天的总量和每个节点每小时的总量' },
  traffic_rollup_days: { label: '流量汇总', hint: '节点每小时、每个订阅每天、链式成员每小时的用量' },
  fetch_log_days: { label: '订阅拉取日志', hint: '每次拉订阅的来源与结果，溯源总览读它' },
  access_days: { label: '访问留证', hint: '节点上报的连接记录，开着访问留证才有' },
  profile_days: { label: '设备与来源画像、在线来源', hint: '每个订阅每天用过的设备与来源' },
  guard_events_days: { label: '风控事件', hint: '拦截与探测的明细' },
  defense_hourly_days: { label: '节点防御 · 按小时', hint: '来源画像与回放按 30 天读，不能少于 30 天' },
  guard_rollup_days: { label: '风控与防御汇总', hint: '每小时、每天的汇总与导入的网关历史' },
  delivery_days: { label: '通知与投递记录', hint: '邮件与 Telegram 投递、站内信、Webhook 投递' },
  metrics_days: { label: '机器指标', hint: '服务器的 CPU、内存、流量曲线；1 天以后降采样' },
  audit_days: { label: '审计日志', hint: '登录、登出之外的全部审计' },
  audit_session_days: { label: '审计 · 登录与登出', hint: '占审计的大头，单独留得短一些' },
}

export const retentionLabel = (field: string) => RETENTION_LABELS[field]?.label ?? field

/** 输入框存原文：清空时不会悄悄变成某个数，保存前校验再转数字 */
export interface RetentionForm {
  days: Record<string, string>
  weekly: boolean
}

export function retentionFormFrom(r: Retention): RetentionForm {
  return { days: Object.fromEntries(r.items.map((it) => [it.field, String(it.days)])), weekly: r.weekly_full_backup }
}

/** 与后端 ValidateRetention 同键（days.<字段>）同文案；后端只收整数，非整数在这里先拦 */
export function retentionErrors(form: RetentionForm, items: RetentionItem[]): Record<string, string> {
  const out: Record<string, string> = {}
  const n = (field: string) => Number(form.days[field])
  for (const it of items) {
    const raw = (form.days[it.field] ?? '').trim()
    if (raw === '') out[`days.${it.field}`] = '必填'
    else if (!/^\d+$/.test(raw)) out[`days.${it.field}`] = '填整数天数'
    else if (n(it.field) < it.min || n(it.field) > it.max) out[`days.${it.field}`] = `要在 ${it.min} 到 ${it.max} 天之间`
  }
  if (Object.keys(out).length === 0) {
    if (n('user_traffic_hourly_days') > n('user_traffic_daily_days')) out['days.user_traffic_hourly_days'] = '按小时的不能比按天的留得久'
    if (n('audit_session_days') > n('audit_days')) out['days.audit_session_days'] = '登录登出不能比其余审计留得久'
  }
  return out
}

/** 整份提交：后端要求每一项都在 */
export function retentionBody(form: RetentionForm, items: RetentionItem[]) {
  return { days: Object.fromEntries(items.map((it) => [it.field, Number(form.days[it.field])])), weekly_full_backup: form.weekly }
}

/** 调短了的项：保存前要确认，下一次清理就删掉更早的数据 */
export function shortenedItems(form: RetentionForm, items: RetentionItem[]): { field: string; label: string; from: number; to: number }[] {
  return items
    .filter((it) => Number(form.days[it.field]) < it.days)
    .map((it) => ({ field: it.field, label: retentionLabel(it.field), from: it.days, to: Number(form.days[it.field]) }))
}

export function isDirty(form: RetentionForm, r: Retention): boolean {
  return form.weekly !== r.weekly_full_backup || r.items.some((it) => (form.days[it.field] ?? '').trim() !== String(it.days))
}

/** 一项管的表现在一共占多少字节；不单独占表的项（如按小时的那一档与按天的共用一张表）回 null */
export function itemBytes(item: RetentionItem, sizes: TableSizes | undefined): number | null {
  if (!sizes || item.tables.length === 0) return null
  const by = new Map(sizes.tables.map((t) => [t.name, t.bytes]))
  return item.tables.reduce((sum, t) => sum + (by.get(t) ?? 0), 0)
}
