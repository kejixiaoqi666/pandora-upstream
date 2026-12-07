import { useQueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'
import { isApiError } from '../core/api-error'
import { failureText } from '../core/error-ref'
import { endsIntent, type IntentKey } from '../core/intent'
import { focusFirstError, useToast } from '../ui'

// ---------------------------------------------------------------------------
// 幂等键：实现收在 core/intent.ts（两个入口共用一份），这里原样转出，
// 后台各页照旧从 actions 取 useIntentKey / endsIntent。
// 自己先处理某些 4xx（如 409 标到表单）、不经 useFailure 的分支，在 catch 开头直接用 endsIntent。
// ---------------------------------------------------------------------------
export { endsIntent, useIntentKey } from '../core/intent'

// ---------------------------------------------------------------------------
// 写失败：带 fields 且调用方能标表单的交给表单；
// 其它用 Toast 说服务端的话（ApiError.message 是可直接展示的中文），服务端出错（5xx）时末尾带排障编号（core/error-ref）。
// 带幂等键的写操作把 intent 一并交进来，键的去留在这一处按 endsIntent 定，页面不各写一遍。
// ---------------------------------------------------------------------------
type FailureAction = { kind: 'fields'; fields: Record<string, string> } | { kind: 'toast'; message: string; reload?: true }

/**
 * 版本冲突（409 conflict，多是 row_version 过期）：页面这边自动重取最新数据（第 3 批轻量化），
 * 所以服务端话尾的「请刷新后重试」改成「已载入最新，请再操作一次」，不让管理员自己去刷新。
 * 有未保存改动的编辑表单不受影响：表单是本地状态，重取只会让它亮出「载入最新」横幅。
 */
export function conflictText(message: string): string {
  const head = message.replace(/[，,]?s*(请)?刷新.*$/, '')
  return `${head}，已载入最新，请再操作一次`
}

export function classifyFailure(error: unknown, canMarkFields: boolean): FailureAction {
  if (isApiError(error) && Object.keys(error.fields).length > 0) {
    if (canMarkFields) return { kind: 'fields', fields: { ...error.fields } }
    // 没有表单可标时，原因还在 fields 里（422 的 message 只是统一的「请求参数校验未通过」）：提示第一条原因，不丢掉
    const [first, ...rest] = Object.values(error.fields).filter((v) => v.trim() !== '')
    if (first !== undefined) return { kind: 'toast', message: rest.length > 0 ? `${first}（另有 ${rest.length} 处要改）` : first }
  }
  if (isApiError(error, 'conflict') && error.status === 409) return { kind: 'toast', message: conflictText(error.message), reload: true }
  return { kind: 'toast', message: failureText(error, '操作失败，请稍后重试') }
}

export interface FailureOptions {
  /** 能标到表单时传：422 的 fields 交给它，不再 Toast */
  fields?: (fields: Record<string, string>) => void
  /** 这次写操作用的幂等键槽位：失败结束意图时在这里 reset */
  intent?: Pick<IntentKey, 'reset'>
}

/** 第二参数可以只传标表单的回调（无幂等键的写操作），也可以传 FailureOptions */
export type Fail = (error: unknown, handle?: FailureOptions['fields'] | FailureOptions) => boolean

/**
 * 写失败的完整处理（纯函数内核，toast 由调用方注入）：先按 endsIntent 定幂等键去留，再
 * 静默 / 标表单 / Toast。返回 true 表示已处理（静默或已标到表单），调用方不必再提示；false 表示已 Toast
 */
export function handleFailure(error: unknown, handle: Parameters<Fail>[1], toast: (message: string) => void, reload?: () => void): boolean {
  const { fields: setFields, intent }: FailureOptions = typeof handle === 'function' ? { fields: handle } : (handle ?? {})
  if (intent && endsIntent(error)) intent.reset()
  const action = classifyFailure(error, setFields !== undefined)
  if (action.kind === 'fields') setFields?.(action.fields)
  if (action.kind === 'toast') {
    toast(action.message)
    if (action.reload) reload?.()
  }
  return action.kind !== 'toast'
}

export function useFailure(): Fail {
  const toast = useToast()
  const client = useQueryClient()
  // 冲突时把本入口全部查询标旧（后台有自己的 QueryClient）：正在显示的立刻重取，别的下次打开再取
  return useCallback<Fail>(
    (error, handle) => {
      const handled = handleFailure(error, handle, (message) => toast(message, 'danger'), () => void client.invalidateQueries())
      // handled 为真 = 已把字段错误标到表单（classifyFailure 的 'fields' 分支）：滚到并聚焦第一个出错字段
      if (handled) focusFirstError()
      return handled
    },
    [toast, client],
  )
}
