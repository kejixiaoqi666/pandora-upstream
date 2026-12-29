import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useApi } from '../../../shell/runtime'
import { ConfirmModal, Select, useToast } from '../../../ui'
import { TRACK_LABEL } from './behavior-logic'
import { useApproveWatch } from './behavior-queries'
import type { ReviewQueueItem } from './behavior-schemas'
import { GK, useFailure, useIntentKey, useInvalidateGuard } from './queries'
import { watchGroupsResponse } from './watch-schemas'
import css from './guard.module.css'

export type ApproveTarget = Pick<ReviewQueueItem, 'user_id' | 'email' | 'primary_track'>

/** 待人工审核的账号入观察组：系统不会自动拉人进组，管理员点了确认才签发唯一诱饵。打开时才挂载，每次都是新表单 */
export function ApproveWatchModal({ target, onClose }: { target: ApproveTarget; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateGuard()
  const intent = useIntentKey()
  const approve = useApproveWatch()
  const [groupId, setGroupId] = useState('')
  const watchGroups = useQuery({
    queryKey: [...GK, 'watch-groups'],
    retry: false,
    queryFn: ({ signal }) => api.get('v1/guard/watch-groups', watchGroupsResponse, { signal }),
  })
  const groupOptions = (watchGroups.data?.groups ?? [])
    .filter((g) => !g.closed)
    .map((g) => ({ value: String(g.id), label: `${g.name}（${g.members} 份订阅）` }))

  const submit = async () => {
    const parsedGroup = groupId ? Number(groupId) : undefined
    const key = intent.keyFor([target.user_id, parsedGroup ?? 0])
    try {
      await approve.mutateAsync({ userId: target.user_id, watchGroupId: parsedGroup, idempotencyKey: key })
      intent.reset()
      toast('已加入观察组并下发唯一诱饵')
      onClose()
      void invalidate()
    } catch (e) {
      fail(e, { intent })
    }
  }

  const track = target.primary_track ? TRACK_LABEL[target.primary_track] : undefined
  return (
    <ConfirmModal
      open
      title="入观察组并下发唯一诱饵？"
      confirmLabel="入组并签发诱饵"
      onCancel={onClose}
      onConfirm={submit}
      body={
        <div className={css.modalFields}>
          <p className={css.modalLead}>
            给 <strong>{target.email || target.user_id.slice(0, 8)}</strong>
            {track ? `（主轨：${track}）` : ''} 签发只有他有的诱饵地址；他领走之后诱饵被别处探到，才算坐实。
          </p>
          <Select label="目标观察组" emptyOption="默认观察组（自动分配）" options={groupOptions} value={groupId} onChange={(e) => setGroupId(e.target.value)} />
        </div>
      }
    />
  )
}
