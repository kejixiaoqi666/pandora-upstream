import type { UserStatus } from './schemas'

// ---------------------------------------------------------------------------
// 账号级操作清单：用户列表的行菜单与详情页「更多操作」共用这一份（以后加操作只改这里），
// 另有批量操作：哪一项该给、哪一项灰着（说原因）、批量时谁能做谁要跳过。
// 全是纯函数；执行（弹窗、跳转、调接口）在 UserMore.tsx / UserActions.tsx。
// ---------------------------------------------------------------------------

export type RowActionKey =
  | 'detail'
  | 'email'
  | 'note'
  | 'referrer'
  | 'password'
  | 'mail'
  | 'balance'
  | 'order'
  | 'reveal'
  | 'rotate'
  | 'resetTraffic'
  | 'orders'
  | 'traffic'
  | 'disable'
  | 'ban'
  | 'enable'
  | 'delete'
  | 'purge'
  | 'insider'

/** 要弹对话框的几项（对话框由 UserMore.tsx 的 UserDialogs 统一挂载）；启停直接做（status-action.ts）；其余是跳转 */
export type DialogAction = Extract<RowActionKey, 'email' | 'note' | 'referrer' | 'password' | 'mail' | 'balance' | 'reveal' | 'rotate' | 'resetTraffic' | 'delete' | 'purge' | 'insider'>

const DIALOG_ACTIONS: ReadonlySet<RowActionKey> = new Set<DialogAction>(['email', 'note', 'referrer', 'password', 'mail', 'balance', 'reveal', 'rotate', 'resetTraffic', 'delete', 'purge', 'insider'])

export function isDialogAction(key: RowActionKey): key is DialogAction {
  return DIALOG_ACTIONS.has(key)
}

/** 点了就做、Toast 带「撤销」的三项，值是要设成的账号状态 */
export const STATUS_ACTIONS = { disable: 'suspended', ban: 'banned', enable: 'active' } as const
export type StatusAction = keyof typeof STATUS_ACTIONS

export function isStatusAction(key: RowActionKey): key is StatusAction {
  return key in STATUS_ACTIONS
}

export interface RowAction {
  key: RowActionKey
  label: string
  /** 灰着的原因；null 表示能点 */
  reason: string | null
  danger?: boolean
  /** 前面插一条分隔线 */
  separator?: boolean
}

/** 清单只看账号状态与有没有订阅：列表行的 current_subscription 与详情的 subscriptions 数组都能折成这两样 */
export interface ActionSubject {
  status: UserStatus
  hasSub: boolean
}

const NO_SUB = '这个用户没有订阅'

/** 账号级操作：分组依次是 查看 / 资料 / 订阅与订单 / 流量 / 账号处置（停用与封禁效果一样、只是记的状态不同）；不能用的灰着并写清原因 */
export function rowActions(u: ActionSubject): RowAction[] {
  const deleted = u.status === 'deleted'
  const disabled = u.status === 'suspended' || u.status === 'banned'
  const gone = deleted ? '账号已注销' : null
  const noSub = gone ?? (u.hasSub ? null : NO_SUB)
  return [
    { key: 'detail', label: '查看与编辑', reason: null },
    { key: 'email', label: '修改邮箱', reason: gone, separator: true },
    { key: 'note', label: '显示名与备注', reason: gone },
    { key: 'referrer', label: '修改邀请人', reason: gone },
    { key: 'password', label: '重置登录密码', reason: gone },
    { key: 'mail', label: '发邮件', reason: gone },
    // 12-06 对比实验：调余额不用先进详情（改前 6 次点击、3 次跳页），一个弹窗里填写并长按确认
    { key: 'balance', label: '调整余额', reason: gone, separator: true },
    { key: 'order', label: '分配订单', reason: gone },
    { key: 'reveal', label: '复制订阅链接', reason: noSub },
    { key: 'rotate', label: '重置订阅链接', reason: noSub },
    { key: 'resetTraffic', label: '重置流量', reason: noSub },
    { key: 'orders', label: 'TA 的订单', reason: null, separator: true },
    { key: 'traffic', label: 'TA 的流量与设备', reason: null },
    ...(disabled
      ? [{ key: 'enable', label: '启用账号', reason: gone, separator: true } as const]
      : [
          { key: 'disable', label: '停用账号', reason: gone ?? (u.status === 'active' ? null : '只有正常的账号才能停用'), danger: true, separator: true } as const,
          { key: 'ban', label: '封禁账号', reason: gone ?? (u.status === 'active' ? null : '只有正常的账号才能封禁'), danger: true } as const,
        ]),
    { key: 'insider', label: '内鬼组…', reason: gone, danger: true },
    { key: 'delete', label: '注销账号', reason: gone, danger: true },
    { key: 'purge', label: '彻底删除…', reason: null, danger: true },
  ]
}

/**
 * 菜单分两级（12-06 xiaobai 定「⋯」一级不超过 8 项，不常用的收进「更多」）：一级按组排，组间画分隔线。
 * 依据：对比实验的高频任务「找到用户并改余额」；客服常做的「用户连不上」三件（复制、重置订阅链接，重置流量）与重置密码；
 * 处置放启用 / 停用（12-06 xiaobai：停用不常驻在行上，收进这里，红字；封禁效果与停用一样，进「更多」）。资料修改、TA 的订单 / 流量在详情右栏和页签里都有，注销、彻底删除、内鬼组不常用又危险。
 */
const PRIMARY_GROUPS: readonly (readonly RowActionKey[])[] = [['detail'], ['balance', 'reveal', 'rotate', 'resetTraffic', 'password'], ['enable', 'disable']]
const PRIMARY_KEYS: ReadonlySet<RowActionKey> = new Set(PRIMARY_GROUPS.flat())

export function splitActions(actions: readonly RowAction[]): { primary: RowAction[]; more: RowAction[] } {
  const byKey = new Map(actions.map((a) => [a.key, a]))
  // 分隔线画在每组里第一个在场的项上（处置组「启用 / 停用」按账号状态只出现一个）
  const primary = PRIMARY_GROUPS.flatMap((group, i) =>
    group.flatMap((key) => byKey.get(key) ?? []).map((a, j) => ({ ...a, separator: i > 0 && j === 0 })),
  )
  return { primary, more: actions.filter((a) => !PRIMARY_KEYS.has(a.key)) }
}

export type BulkKind = 'disable' | 'enable' | 'group' | 'delete'

export const BULK_LABEL: Readonly<Record<BulkKind, string>> = {
  disable: '停用',
  enable: '启用',
  group: '调整用户组',
  delete: '注销',
}

export interface BulkPlan<T> {
  /** 能做的 */
  todo: T[]
  /** 跳过的：已经是目标状态、已注销、不适用 */
  skipped: T[]
}

/**
 * 批量时谁能做：停用只给正常的；启用只给已停用或封禁的；注销只给没注销的；调整用户组给没注销的。
 * 管理员账号、最后一个管理员这类只有后端知道，做的时候由后端拒绝、计入失败。
 */
export function bulkPlan<T extends { status: UserStatus }>(rows: readonly T[], kind: BulkKind): BulkPlan<T> {
  const ok = (u: T): boolean => {
    switch (kind) {
      case 'disable':
        return u.status === 'active'
      case 'enable':
        return u.status === 'suspended' || u.status === 'banned'
      case 'group':
      case 'delete':
        return u.status !== 'deleted'
    }
  }
  return { todo: rows.filter(ok), skipped: rows.filter((u) => !ok(u)) }
}

/** 一批操作的结果：成功几个、失败几个（附前几条原因，免得整页是红的） */
export interface BulkOutcome {
  done: number
  failed: Array<{ label: string; message: string }>
}

export function outcomeSummary(kind: BulkKind, o: BulkOutcome, skipped: number): { text: string; tone: 'ok' | 'danger' } {
  const parts = [`${BULK_LABEL[kind]}成功 ${o.done} 个`]
  if (skipped > 0) parts.push(`跳过 ${skipped} 个（不适用）`)
  if (o.failed.length > 0) {
    const first = o.failed
      .slice(0, 2)
      .map((f) => `${f.label}：${f.message}`)
      .join('；')
    parts.push(`失败 ${o.failed.length} 个${first ? `（${first}${o.failed.length > 2 ? '…' : ''}）` : ''}`)
  }
  return { text: parts.join('，'), tone: o.failed.length > 0 ? 'danger' : 'ok' }
}

/**
 * 并发数受限地逐个执行：不一次打出几十个请求；任何一个失败不影响其余。
 * run 抛出的错误经 describe 转成一句话。
 */
export async function runBulk<T>(
  rows: readonly T[],
  run: (row: T) => Promise<void>,
  label: (row: T) => string,
  describe: (error: unknown) => string,
  concurrency = 3,
): Promise<BulkOutcome> {
  const out: BulkOutcome = { done: 0, failed: [] }
  let next = 0
  const worker = async () => {
    for (;;) {
      const i = next++
      if (i >= rows.length) return
      const row = rows[i]!
      try {
        await run(row)
        out.done += 1
      } catch (e) {
        out.failed.push({ label: label(row), message: describe(e) })
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(concurrency, rows.length) }, worker))
  return out
}
