import { href } from '../../../core/router'
import { useAlertCount } from '../security/alertsQueries'
import { useGuardAttention } from './behaviorQueries'
import css from './guard.module.css'

/** 防御页顶上的待处理条：有账号等着复核、有案件没结就提醒，点进去处理；没有就不画 */
export function AttentionBar() {
  const { data } = useGuardAttention()
  const alerts = useAlertCount() ?? 0
  if (!data) return null
  const items: Array<{ text: string; to: string }> = []
  if (alerts > 0) items.push({ text: `待确认告警 ${alerts} 条`, to: '/security/logs/alerts' })
  if (data.would_ban > 0) items.push({ text: `建议封禁 ${data.would_ban} 个账号`, to: '/security/todo/behavior' })
  if (data.watch > 0) items.push({ text: `关注 ${data.watch} 个账号`, to: '/security/todo/behavior' })
  if (data.open_cases > 0) items.push({ text: `处理中案件 ${data.open_cases} 个`, to: '/security/todo/cases' })
  if (data.challenged_24h > 0) items.push({ text: `24 小时内要求验证 ${data.challenged_24h} 次`, to: '/security/protect/sub' })
  if (items.length === 0) return null
  return (
    <div className={css.attention} role="status">
      <strong>待处理</strong>
      {items.map((i) => (
        <a key={i.text} href={href(i.to)}>
          {i.text}
        </a>
      ))}
    </div>
  )
}
