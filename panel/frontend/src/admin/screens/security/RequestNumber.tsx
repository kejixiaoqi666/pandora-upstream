import { href } from '../../../core/router'
import { requestCorrelation } from './request-correlation'
import css from './RequestNumber.module.css'

/** 没有整行详情的列表，只展开所选记录的编号，不按尾号查找另一条记录。 */
export function RequestNumber({ id }: { id: string | null }) {
  const ref = requestCorrelation(id)
  if (!ref.full) return <small className={css.missing} title={ref.detail}>{ref.short}</small>
  return (
    <details className={css.number}>
      <summary title={ref.title}>{ref.short}</summary>
      <code>{ref.full}</code>
      <a href={href('/security/logs/history', { request_id: ref.full })}>用全号查订阅</a>
    </details>
  )
}
