import { useCallback, useState, type ReactNode } from 'react'
import { useApi } from '../../../shell/runtime'
import { DangerConfirm, useToast } from '../../../ui'
import { useFailure } from '../../actions'
import { statusSetSchema, useInvalidateUsers } from './queries'
import { userLabel } from './logic'
import type { UserStatus } from './schemas'

// ---------------------------------------------------------------------------
// 启用 / 停用 / 封禁：列表行末按钮、行菜单、详情页「更多操作」与顶部横幅都走这一个。
// 停用、封禁先弹长按确认（2026-12-06 xiaobai「高风险操作都加上长按确认」）：踢下线、断节点撤销不回来，
// 11-10「不弹框、靠撤销」对它们不成立。启用照旧点了就做、Toast 带「撤销」。
// ---------------------------------------------------------------------------

export type StatusTarget = 'active' | 'suspended' | 'banned'

export interface StatusSubject {
  id: string
  email: string
  status: UserStatus
  /** 只有详情知道；是管理员时确认框多一条风险 */
  is_admin?: boolean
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

/** 停用、封禁的确认框写什么：两者效果一样，只是记的状态不同 */
export function statusConfirmView(user: StatusSubject, target: 'suspended' | 'banned') {
  const verb = target === 'banned' ? '封禁' : '停用'
  return {
    title: `${verb} ${userLabel(user)}？`,
    consequence: '立即生效：他的全部登录会话失效，节点马上断开，套餐不能再用（到期时间照常走，不顺延）。之后可以再启用，但他得重新登录、重新连接。',
    risks: user.is_admin ? [{ title: '这是管理员账号', detail: `${verb}后他马上进不了后台。` }] : [],
    confirmLabel: `按住${verb}`,
  }
}

/** 返回发起函数与要挂到页面上的确认框 */
export function useSetStatus(): { setStatus: (user: StatusSubject, target: StatusTarget) => void; confirm: ReactNode } {
  const api = useApi()
  const toast = useToast()
  const fail = useFailure()
  const invalidate = useInvalidateUsers()
  const [pending, setPending] = useState<{ user: StatusSubject; target: 'suspended' | 'banned' } | null>(null)

  const post = useCallback(
    async (u: StatusSubject, t: StatusTarget) => {
      await api.post(`v1/users/${encodeURIComponent(u.id)}/status`, statusSetSchema, { body: { status: t } })
      void invalidate()
    },
    [api, invalidate],
  )

  // 启用：点了就做；撤销回到原来的停用 / 封禁（回到受限状态，不再确认）
  const enable = useCallback(
    async (u: StatusSubject) => {
      const label = userLabel(u)
      try {
        await post(u, 'active')
        const back = undoTarget(u.status, 'active')
        const undo = async (to: StatusTarget) => {
          try {
            await post({ ...u, status: 'active' }, to)
            toast(`已撤销，${label} 恢复为${to === 'banned' ? '封禁' : '停用'}`)
          } catch (e) {
            fail(e)
          }
        }
        toast(statusDoneText(label, 'active'), 'ok', back ? { action: { label: '撤销', onClick: () => void undo(back) } } : undefined)
      } catch (e) {
        fail(e)
      }
    },
    [post, toast, fail],
  )

  const setStatus = useCallback(
    (user: StatusSubject, target: StatusTarget) => {
      if (target === 'active') void enable(user)
      else setPending({ user, target })
    },
    [enable],
  )

  const view = pending && statusConfirmView(pending.user, pending.target)
  const confirm = (
    <DangerConfirm
      open={pending !== null}
      onClose={() => setPending(null)}
      title={view?.title ?? ''}
      consequence={view?.consequence ?? ''}
      risks={view?.risks ?? []}
      confirmLabel={view?.confirmLabel ?? ''}
      onConfirm={async () => {
        if (!pending) return
        // 失败（409 自己、最后一个管理员、已注销；422）的原因留在确认框里
        await post(pending.user, pending.target)
        setPending(null)
        toast(statusDoneText(userLabel(pending.user), pending.target))
      }}
    />
  )
  return { setStatus, confirm }
}
