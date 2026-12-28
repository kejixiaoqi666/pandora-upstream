// 用户详情「操作记录」页签的纯逻辑：类别筛选项、谁做的、一行摘要。数据来自 GET v1/users/:id/timeline（与审计列表同形）。
import { EMPTY_VALUE } from '../../../core/format'
import { actionLabel, ACTOR_LABEL, objectLabel, reasonLabel } from '../security/logic'
import type { AuditEvent } from '../security/schemas'

export const TIMELINE_PAGE = 50

/** value 与后端 audit/service/timeline.go 的类别一一对应；空串是全部 */
export const TIMELINE_CATEGORIES = [
  { value: '', label: '全部' },
  { value: 'security', label: '登录与安全' },
  { value: 'orders', label: '订单与付款' },
  { value: 'subscription', label: '订阅' },
  { value: 'tickets', label: '工单' },
  { value: 'money', label: '佣金与提现' },
  { value: 'admin', label: '管理员操作' },
] as const

export type TimelineCategory = (typeof TIMELINE_CATEGORIES)[number]['value']

/** 谁做的：时间线里的事件要么是本人，要么是别人对这个账号做的；匿名多半是别人试这个账号的口令 */
export function timelineWho(e: Pick<AuditEvent, 'actor_kind' | 'actor_email'>): string {
  switch (e.actor_kind) {
    case 'user':
      return '本人'
    case 'admin':
      return e.actor_email ? `管理员 ${e.actor_email}` : ACTOR_LABEL.admin
    case 'anonymous':
      return '未登录的来源'
    default:
      return ACTOR_LABEL[e.actor_kind]
  }
}

/** 「做了什么」下面的小字：对象不是这个账号本身才写（对象是账号时就是这个人），再加原因 */
export function timelineNote(e: Pick<AuditEvent, 'resource_type' | 'resource_id' | 'resource_label' | 'reason'>): string {
  const parts: string[] = []
  if (e.resource_type !== 'user') {
    const o = objectLabel(e)
    if (o !== EMPTY_VALUE) parts.push(o)
  }
  const reason = reasonLabel(e.reason)
  if (reason) parts.push(`原因：${reason}`)
  return parts.join(' · ')
}

/** 行的标题：动作中文名；没有映射时回动作代号 */
export function timelineTitle(e: Pick<AuditEvent, 'action'>): string {
  return actionLabel(e.action)
}
