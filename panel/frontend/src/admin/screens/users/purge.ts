// 彻底删除的预览文案：后端 user_purge_counts 给各类数据的条数，这里翻成「会清掉」与「会保留」两张清单。

export interface PurgeLine {
  label: string
  count: number
}

const DELETE_LABELS: ReadonlyArray<readonly [string, string]> = [
  ['tickets', '工单'],
  ['ticket_messages', '工单消息'],
  ['subscriptions_deleted', '没有订单引用的订阅'],
  ['subscription_events', '订阅事件'],
  ['subscription_traffic', '流量与用量记录'],
  ['subscription_logs', '订阅拉取与在线记录、流量重置记录'],
  ['subscription_credentials', '订阅链接凭据'],
  ['notifications', '站内信与通知记录'],
  ['guard_records', '防御与风控记录'],
]

const KEEP_LABELS: ReadonlyArray<readonly [string, string]> = [
  ['orders_kept', '订单'],
  ['subscriptions_kept', '被订单引用的订阅（只清掉名称）'],
  ['ledger_accounts_kept', '余额账户'],
  ['commission_kept', '佣金记录'],
  ['withdrawals_kept', '提现记录（收款账号会清掉）'],
]

const lines = (table: ReadonlyArray<readonly [string, string]>, counts: Readonly<Record<string, number>>): PurgeLine[] =>
  table.map(([key, label]) => ({ label, count: counts[key] ?? 0 })).filter((l) => l.count > 0)

/** 会物理清掉的、会保留的（只列有数据的项） */
export function purgeSummary(counts: Readonly<Record<string, number>>): { deleted: PurgeLine[]; kept: PurgeLine[] } {
  return { deleted: lines(DELETE_LABELS, counts), kept: lines(KEEP_LABELS, counts) }
}

/** 清掉的结果一句话，给 toast 用 */
export function purgeDoneText(shortId: string, counts: Readonly<Record<string, number>>): string {
  const total = purgeSummary(counts).deleted.reduce((n, l) => n + l.count, 0)
  return `已彻底删除 #${shortId}，清掉 ${total} 条数据`
}
