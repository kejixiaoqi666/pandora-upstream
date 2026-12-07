import { useState } from 'react'
import { useApi } from '../../../shell/runtime'
import { HoldButton, useToast } from '../../../ui'
import { useFailure } from '../../actions'
import { userPurgedSchema, useUserPurgePreview, type UserDetail } from './queries'
import { ActionModal } from '../../kit'
import { purgeDoneText, purgeSummary, type PurgeLine } from './purge'
import css from './PurgeDialog.module.css'
import users from './Users.module.css'

function Lines({ title, lines, empty }: { title: string; lines: PurgeLine[]; empty: string }) {
  return (
    <div>
      <h4 className={css.listTitle}>{title}</h4>
      {lines.length === 0 ? (
        <div className={css.empty}>{empty}</div>
      ) : (
        <ul className={css.list}>
          {lines.map((l) => (
            <li key={l.label}>
              <span>{l.label}</span>
              <span className={css.count}>{l.count}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

/**
 * 彻底删除：先注销（若还没注销），再物理清掉工单、流量、日志、凭据、通知、防御记录；
 * 订单、账本、佣金、提现、礼品卡兑换、推荐关系、审计保留（去标识）。同邮箱日后再注册会被标出。
 * 打开时先取预览（GET purge-preview），有拦截原因就不能提交；只留一个红按钮确认，不填原因、不抄邮箱（11-10，请求体 {}）；
 */
export function PurgeDialog({ user, open, onClose, onDone }: { user: UserDetail; open: boolean; onClose: () => void; onDone: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const preview = useUserPurgePreview(user.id, open)
  const [busy, setBusy] = useState(false)

  const blockers = preview.data?.blockers ?? []
  const summary = preview.data ? purgeSummary(preview.data.counts) : null
  const canDelete = preview.data !== undefined && blockers.length === 0

  const submit = async () => {
    setBusy(true)
    try {
      const r = await api.post(`v1/users/${encodeURIComponent(user.id)}/purge`, userPurgedSchema, { body: {} })
      toast(purgeDoneText(r.short_id, r.counts))
      onClose()
      onDone()
    } catch (e) {
      fail(e)
    } finally {
      setBusy(false)
    }
  }

  return (
    <ActionModal open={open} title={`彻底删除 ${user.email}？`} busy={busy} confirm="彻底删除" tone="danger" disabled={!canDelete} holdButton={<HoldButton busy={busy} disabled={!canDelete} onConfirm={() => void submit()}>按住彻底删除</HoldButton>} onCancel={onClose} onConfirm={() => void submit()}>
      <p className={users.dialogText}>
        先按「注销」处理（停订阅、作废未打款佣金、吊销登录、邮箱换成占位），再把下面左边这些数据从库里<strong>物理清掉</strong>；右边这些账务记录保留，但已不再指向任何个人信息。同一个邮箱日后再注册，后台会标出「曾被彻底删除」。<strong>不可撤销。</strong>
      </p>
      {preview.isPending && <div className={css.empty}>正在统计这个账号的数据…</div>}
      {preview.isError && <div className={css.blocker}>读取失败，请关闭后重试。</div>}
      {blockers.map((b) => (
        <p key={b} className={css.blocker} role="alert">
          {b}
        </p>
      ))}
      {summary && (
        <div className={css.lists}>
          <Lines title="会清掉" lines={summary.deleted} empty="没有要清的数据" />
          <Lines title="会保留（去标识）" lines={summary.kept} empty="没有账务记录" />
        </div>
      )}
    </ActionModal>
  )
}
