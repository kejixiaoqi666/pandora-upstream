import { useCallback } from 'react'
import { isApiError } from '../../../core/api'
import { useApi } from '../../../shell/runtime'
import { useToast } from '../../../ui'
import { useFailure } from '../../actions'
import { statusSetSchema, useInvalidateUsers } from './api'
import { userLabel } from './model'
import type { UserStatus } from './schemas'

// ---------------------------------------------------------------------------
// 启用 / 停用 / 封禁直接做（2026-11-10 第三批「操作范式」）：不弹对话框、不要原因，
// POST v1/users/{id}/status 后 Toast 带「撤销」——撤销就是再发一次反向状态。
// 列表行末按钮、行菜单、详情页「更多操作」与顶部横幅都走这一个。
// ---------------------------------------------------------------------------

export type StatusTarget = 'active' | 'suspended' | 'banned'

export interface StatusSubject {
  id: string
  email: string
  status: UserStatus
}

/** 目标状态对应的提示（带用户名）；撤销后的提示另算 */
export function statusDoneText(label: string, target: StatusTarget): string {
  switch (target) {
    case 'active':
      return `已启用 ${label}`
    case 'suspended':
      return `已停用 ${label}，登录会话已全部失效`
    case 'banned':
      return `已封禁 ${label}，登录会话已全部失效`
  }
}

/** 撤销要回到的状态：启用的撤销回到原来的停用 / 封禁，停用或封禁的撤销就是启用 */
export function undoTarget(before: UserStatus, target: StatusTarget): StatusTarget | null {
  if (target === 'active') return before === 'suspended' || before === 'banned' ? before : null
  return 'active'
}

export function useSetStatus(): (user: StatusSubject, target: StatusTarget) => Promise<void> {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateUsers()

  return useCallback(
    (user, target) => {
      const run = async (u: StatusSubject, t: StatusTarget, undoing: boolean): Promise<void> => {
        const label = userLabel(u)
        try {
          await api.post(`v1/users/${encodeURIComponent(u.id)}/status`, statusSetSchema, { body: { status: t } })
          void invalidate()
          if (undoing) {
            toast(`已撤销，${label} 恢复为${t === 'active' ? '正常' : t === 'banned' ? '封禁' : '停用'}`)
            return
          }
          const back = undoTarget(u.status, t)
          toast(statusDoneText(label, t), 'ok', back ? { action: { label: '撤销', onClick: () => void run({ ...u, status: t }, back, true) } } : undefined)
        } catch (e) {
          // 422 没有 fields；409 是「自己」「最后一个管理员」或「账号已注销」
          if (isApiError(e, 'validation_failed')) toast(e.message, 'danger')
          else fail(e)
        }
      }
      return run(user, target, false)
    },
    [api, toast, fail, invalidate],
  )
}
