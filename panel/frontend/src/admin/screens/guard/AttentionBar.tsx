import { href } from '../../../core/router'
import { useAlertCount } from '../security/alerts-queries'
import { useGuardAttention } from './behavior-queries'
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
  // 「24 小时内要求验证」不是待办，且与防御概况的「要求先验证」重复，不放在这里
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
