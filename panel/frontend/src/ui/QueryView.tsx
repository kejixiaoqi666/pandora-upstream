import type { ReactNode } from 'react'
import { isApiError } from '../core/api-error'
import { errorRef } from '../core/error-ref'
import { Button } from './Button'
import { Empty } from './Empty'
import { Skeleton } from './Skeleton'
import css from './QueryView.module.css'

/** useQuery 结果里用到的那几项 */
export interface QueryLike<T> {
  data: T | undefined
  isPending: boolean
  isError: boolean
  error: unknown
  refetch: () => unknown
}

export interface QueryViewProps<T> {
  query: QueryLike<T>
  /** 数据为空时渲染：一句现状 + 一句能做什么 */
  empty: ReactNode
  /** 判断空；不传时数组按长度，其它一律非空 */
  isEmpty?: (data: T) => boolean
  /** 加载骨架行数，默认 3 */
  rows?: number
  children: (data: T) => ReactNode
}

export function QueryView<T>({ query, empty, isEmpty, rows = 3, children }: QueryViewProps<T>) {
  if (query.isPending) {
    return (
      <div className={css.loading} role="status" aria-label="加载中">
        {Array.from({ length: rows }, (_, i) => (
          <Skeleton key={i} height={40} />
        ))}
      </div>
    )
  }
  if (query.isError || query.data === undefined) {
    // 接口 404 是正常结果（地址里的 id 已被删除或从未存在），不当作报错
    if (isApiError(query.error) && query.error.status === 404) return <Empty bare title="不存在或已删除" description="要查看的数据不存在，或已被删除。" />
    // 被边缘防护（Cloudflare 质询 / WAF / nginx 限速）拦下：重试同一个请求只会再被拦一次，
    // 所以不给「重试」，指向真正有用的动作（弹窗里的刷新页面）
    if (isApiError(query.error) && query.error.intercepted) {
      return <Empty bare title="请求被安全验证拦截" description="这块内容暂时读不到。请用页面上的提示刷新页面，完成人机验证后再继续。" />
    }
    // 读取失败一律是意外：有排障编号就带上（不分 4xx / 5xx），用户报错时能对到日志里那一次
    const ref = errorRef(query.error)
    const reason = isApiError(query.error) ? query.error.message : '暂时连不上服务器。'
    return (
      <Empty
        bare
        title="读取失败"
        description={ref ? `${reason}（排障编号 ${ref}）` : reason}
        action={
          <Button size="sm" onClick={() => void query.refetch()}>
            重试
          </Button>
        }
      />
    )
  }
  const data = query.data
  const blank = isEmpty ? isEmpty(data) : Array.isArray(data) && data.length === 0
  return <>{blank ? empty : children(data)}</>
}
