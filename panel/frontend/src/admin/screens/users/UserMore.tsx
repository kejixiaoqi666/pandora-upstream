import { useEffect, useRef, useState } from 'react'
import { Menu, type MenuEntry, type MenuProps } from '../../../ui'
import { useInvalidateUsers, type UserDetail } from './queries'
import { BalanceDialog, RevealDialog, ResetPasswordDialog, RotateDialog } from './dialogs'
import { currentSubscription } from './logic'
import { isStatusAction, rowActions, splitActions, type DialogAction, type RowAction, type RowActionKey } from './row-actions'
import { ResetTrafficDialog } from './SubEditDialogs'
import { PurgeDialog } from './PurgeDialog'
import { DeleteDialog, EmailDialog, InsiderDialog, MailDialog, NoteDialog, ReferrerDialog } from './UserEditDialogs'

// ---------------------------------------------------------------------------
// 账号级操作的菜单与对话框：用户列表的行菜单与详情页「更多操作」用同一份清单（row-actions.ts），
// 菜单项由 actionEntries 生成，选中要弹对话框的由 UserDialogs 统一挂载（行菜单取到详情后也交给它）；
// 停用 / 封禁 / 启用走 status-action.tsx 的 useSetStatus（停用、封禁自带长按确认框）。
// ---------------------------------------------------------------------------

/** 清单 → 菜单项：灰着的写原因，分隔线不出现在最前面 */
function actionEntries(actions: readonly RowAction[], run: (a: RowAction) => void): MenuEntry[] {
  const out: MenuEntry[] = []
  for (const a of actions) {
    if (a.separator && out.length > 0) out.push({ kind: 'separator', key: `sep-${a.key}` })
    out.push({ kind: 'item', key: a.key, label: a.label, danger: a.danger, disabled: a.reason !== null, hint: a.reason ?? undefined, onSelect: () => run(a) })
  }
  return out
}

/** 详情页的「更多操作」：同一份清单去掉「查看与编辑」（本来就在详情里）；管理员不给注销 */
export function userMenuActions(d: UserDetail): RowAction[] {
  return rowActions({ status: d.status, hasSub: currentSubscription(d.subscriptions) !== undefined }).filter(
    (a) => a.key !== 'detail' && !((a.key === 'delete' || a.key === 'purge') && d.is_admin),
  )
}

type ActionMenuProps = Omit<MenuProps, 'entries' | 'open' | 'onOpenChange'> & { actions: readonly RowAction[]; run: (key: RowActionKey) => void }

/**
 * 两级菜单（splitActions）：一级是常用项加「更多 ›」；点它原地换成不常用的那些，第一项「‹ 返回」。
 * 公共 Menu 选中即关，这里受控地再打开，并把焦点放到二级第一项，方向键、Esc 照常。
 */
export function ActionMenu({ actions, run, ...menu }: ActionMenuProps) {
  const [open, setOpen] = useState(false)
  const [level, setLevel] = useState<'top' | 'more'>('top')
  const box = useRef<HTMLDivElement>(null)
  const refocus = useRef(false)
  const { primary, more } = splitActions(actions)
  const go = (next: 'top' | 'more') => {
    refocus.current = true
    setLevel(next)
    setOpen(true)
  }
  useEffect(() => {
    if (!open || !refocus.current) return
    refocus.current = false
    // 进二级时焦点给第一个操作（不是「返回」），回一级时给第一项
    const items = box.current?.querySelectorAll<HTMLButtonElement>('[role="menuitem"]:not(:disabled)')
    items?.[level === 'more' && items.length > 1 ? 1 : 0]?.focus()
  }, [open, level])
  const entries: MenuEntry[] =
    level === 'top'
      ? [...actionEntries(primary, (a) => run(a.key)), ...(more.length > 0 ? [{ kind: 'separator', key: 'sep-more' } as const, { kind: 'item', key: 'more', label: '更多', hint: '›', onSelect: () => go('more') } as const] : [])]
      : [
          { kind: 'item', key: 'back', label: '‹ 返回', onSelect: () => go('top') },
          { kind: 'separator', key: 'sep-back' },
          // 二级只在账号处置前留一条分隔线：12 项不分组也扫得过来，矮一些不出屏
          ...actionEntries(
            more.map((a) => ({ ...a, separator: isStatusAction(a.key) })),
            (a) => run(a.key),
          ),
        ]
  return (
    <div ref={box} style={{ display: 'contents' }}>
      <Menu
        {...menu}
        entries={entries}
        open={open}
        onOpenChange={(next) => {
          setOpen(next)
          if (!next) setLevel('top')
        }}
      />
    </div>
  )
}

/** 菜单选中的那一个对话框；dialog 为 null 时什么都不挂 */
export function UserDialogs({ d, dialog, onClose }: { d: UserDetail; dialog: DialogAction | null; onClose: () => void }) {
  const invalidate = useInvalidateUsers()
  if (dialog === null) return null
  const done = () => void invalidate()
  const sub = currentSubscription(d.subscriptions)
  switch (dialog) {
    case 'email':
      return <EmailDialog user={d} open onClose={onClose} onDone={done} />
    case 'note':
      return <NoteDialog user={d} open onClose={onClose} onDone={done} />
    case 'referrer':
      return <ReferrerDialog user={d} open onClose={onClose} onDone={done} />
    case 'password':
      return <ResetPasswordDialog user={d} open onClose={onClose} />
    case 'mail':
      return <MailDialog user={d} open onClose={onClose} />
    case 'balance':
      return <BalanceDialog user={d} open onClose={onClose} onDone={done} />
    case 'delete':
      return <DeleteDialog user={d} open onClose={onClose} onDone={done} />
    case 'insider':
      return <InsiderDialog user={d} open onClose={onClose} />
    case 'purge':
      return <PurgeDialog user={d} open onClose={onClose} onDone={done} />
    case 'reveal':
      return <RevealDialog user={d} subscriptionId={sub?.id ?? null} open onClose={onClose} />
    case 'rotate':
      return <RotateDialog user={d} subscriptionId={sub?.id ?? null} open onClose={onClose} onDone={done} />
    case 'resetTraffic':
      return <ResetTrafficDialog user={d} subscription={sub ?? null} onClose={onClose} onDone={done} />
  }
}
