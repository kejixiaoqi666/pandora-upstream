import { useState } from 'react'
import { failureText } from '../../../core/error-ref'
import { useApi } from '../../../shell/runtime'
import { HoldButton, Segmented, Select, useToast } from '../../../ui'
import { useFailure } from '../../actions'
import { okSchema, statusSetSchema, userDeletedSchema, useUser, useUserGroups, type UserRow } from './queries'
import { ActionModal } from '../../kit'
import { assignableGroups, groupOptionLabel } from './groups'
import { userLabel } from './logic'
import { BULK_LABEL, bulkPlan, outcomeSummary, runBulk, type BulkKind, type DialogAction } from './row-actions'
import { UserDialogs } from './UserMore'
import css from './Users.module.css'

// ---------------------------------------------------------------------------
// 行菜单里要弹对话框的几项（改邮箱、备注、邀请人、重置密码、注销、彻底删除、订阅链接、重置流量）：
// 对话框原来都是详情页用的、要完整的用户详情，所以这里点了才按 id 取一次详情，取到再交给详情页同一个宿主 UserDialogs 挂载。
// ---------------------------------------------------------------------------
export interface RowTarget {
  id: string
  action: DialogAction
}

export function RowActionHost({ target, onClose }: { target: RowTarget | null; onClose: () => void }) {
  const detail = useUser(target?.id ?? null)
  const d = target ? detail.data : undefined
  if (!target || !d) return null
  return <UserDialogs d={d} dialog={target.action} onClose={onClose} />
}

// ---------------------------------------------------------------------------
// 批量：对列表里勾选的人逐个调现有的单用户接口（并发 3），做完汇总成功、跳过、失败。
// 不另开后端批量接口：每一次仍走原来的审计与校验；后端拒绝的（自己、最后一个管理员、有未打款提现）计入失败并写原因。
// 11-10 起不填原因、不输确认词：一个确认框就做（停用可选停用 / 封禁，调组选组）；停用与注销按住确认（12-06）。
// ---------------------------------------------------------------------------
export function BulkDialog({
  kind,
  rows,
  onClose,
  onDone,
}: {
  kind: BulkKind | null
  rows: readonly UserRow[]
  onClose: () => void
  onDone: () => void
}) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const groups = useUserGroups()
  const [target, setTarget] = useState<'suspended' | 'banned'>('suspended')
  const [group, setGroup] = useState('')
  const [busy, setBusy] = useState(false)

  if (kind === null) return null
  const plan = bulkPlan(rows, kind)
  const groupOptions = assignableGroups(groups.data ?? []).map((g) => ({ value: g.id, label: groupOptionLabel(g) }))

  const close = () => {
    setGroup('')
    onClose()
  }

  const requestFor = (u: UserRow): Promise<unknown> => {
    const id = encodeURIComponent(u.id)
    switch (kind) {
      case 'disable':
        return api.post(`v1/users/${id}/status`, statusSetSchema, { body: { status: target } })
      case 'enable':
        return api.post(`v1/users/${id}/status`, statusSetSchema, { body: { status: 'active' } })
      case 'group':
        return api.post(`v1/users/${id}/group`, okSchema, { body: { group_id: group } })
      case 'delete':
        return api.post(`v1/users/${id}/delete`, userDeletedSchema, { body: {} })
    }
  }

  const submit = async () => {
    setBusy(true)
    try {
      const outcome = await runBulk(
        plan.todo,
        async (u) => {
          await requestFor(u)
        },
        userLabel,
        (e) => failureText(e, '失败'),
      )
      const sum = outcomeSummary(kind, outcome, plan.skipped.length)
      toast(sum.text, sum.tone)
      close()
      onDone()
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  const n = plan.todo.length
  const title = `${BULK_LABEL[kind]} ${n} 个用户？`
  const skipNote = plan.skipped.length > 0 ? `另有 ${plan.skipped.length} 个不适用，会自动跳过。` : ''
  return (
    <ActionModal
      open
      title={title}
      busy={busy}
      confirm={kind === 'disable' ? (target === 'banned' ? '封禁' : '停用') : BULK_LABEL[kind]}
      tone={kind === 'enable' || kind === 'group' ? 'primary' : 'danger'}
      holdButton={
        kind === 'disable' || kind === 'delete' ? (
          <HoldButton busy={busy} disabled={n === 0} onConfirm={() => void submit()}>
            {`按住${kind === 'disable' ? (target === 'banned' ? '封禁' : '停用') : '注销'}`}
          </HoldButton>
        ) : undefined
      }
      disabled={n === 0 || (kind === 'group' && groups.isPending)}
      onCancel={close}
      onConfirm={() => void submit()}
    >
      {n === 0 ? (
        <p className={css.dialogText}>勾选的用户里没有能{BULK_LABEL[kind]}的。{skipNote}</p>
      ) : (
        <>
          <p className={css.dialogText}>
            {kind === 'disable' && '立即生效：他们的全部登录会话失效，节点马上断开，套餐不能再用（到期时间照常走，不顺延）。'}
            {kind === 'enable' && '他们可以重新登录，没到期的套餐恢复可用（停用期间的时间不补）。'}
            {kind === 'group' && '把他们移到所选的用户组；选「未分组」就是移出分组。'}
            {kind === 'delete' && '匿名化资料并永久停用，停掉全部订阅；订单与账本保留。有已批准还没标记打款的提现的账号会失败。不可撤销。'}
            {skipNote && ` ${skipNote}`}
            {kind !== 'group' && ' 每一个都会写进审计。'}
          </p>
          <p className={css.dialogText}>
            名单：{plan.todo.slice(0, 5).map(userLabel).join('、')}
            {n > 5 ? ` 等 ${n} 个` : ''}
          </p>
          {kind === 'disable' && (
            <div className={css.dialogField}>
              <span className={css.fieldLabel}>方式</span>
              <Segmented
                size="sm"
                label="停用方式"
                options={[
                  { value: 'suspended', label: '停用' },
                  { value: 'banned', label: '封禁' },
                ]}
                value={target}
                onChange={setTarget}
              />
            </div>
          )}
          {kind === 'group' && (
            <Select
              size="sm"
              label="用户组"
              emptyOption="未分组（默认）"
              options={groupOptions}
              value={group}
              onChange={(e) => setGroup(e.target.value)}
            />
          )}
        </>
      )}
    </ActionModal>
  )
}
