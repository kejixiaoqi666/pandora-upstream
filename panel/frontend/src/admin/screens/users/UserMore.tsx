import { type MenuEntry } from '../../../ui'
import { useInvalidateUsers, type UserDetail } from './api'
import { RevealDialog, ResetPasswordDialog, RotateDialog } from './dialogs'
import { currentSubscription } from './model'
import { rowActions, type DialogAction, type RowAction, type RowActionKey } from './rowActions'
import { ResetTrafficDialog } from './SubEditDialogs'
import { PurgeDialog } from './PurgeDialog'
import { DeleteDialog, EmailDialog, InsiderDialog, MailDialog, NoteDialog, ReferrerDialog } from './UserEditDialogs'

// ---------------------------------------------------------------------------
// 账号级操作的菜单与对话框：用户列表的行菜单与详情页「更多操作」用同一份清单（rowActions.ts），
// 菜单项由 actionEntries 生成，选中要弹对话框的由 UserDialogs 统一挂载（行菜单取到详情后也交给它）；
// 停用 / 封禁 / 启用不弹框，调用方用 statusAction.ts 的 useSetStatus 直接做。
// ---------------------------------------------------------------------------

/** 清单 → 菜单项：灰着的写原因，分隔线不出现在最前面 */
export function actionEntries(actions: readonly RowAction[], run: (a: RowAction) => void): MenuEntry[] {
  const out: MenuEntry[] = []
  for (const a of actions) {
    if (a.separator && out.length > 0) out.push({ kind: 'separator', key: `sep-${a.key}` })
    out.push({ kind: 'item', key: a.key, label: a.label, danger: a.danger, disabled: a.reason !== null, hint: a.reason ?? undefined, onSelect: () => run(a) })
  }
  return out
}

/** 详情页的「更多操作」：同一份清单去掉「查看与编辑」（本来就在详情里）；管理员不给注销 */
export function userMenuEntries(d: UserDetail, run: (key: RowActionKey) => void): MenuEntry[] {
  const actions = rowActions({ status: d.status, hasSub: currentSubscription(d.subscriptions) !== undefined }).filter(
    (a) => a.key !== 'detail' && !((a.key === 'delete' || a.key === 'purge') && d.is_admin),
  )
  return actionEntries(actions, (a) => run(a.key))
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
