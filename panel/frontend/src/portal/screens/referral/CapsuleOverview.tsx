import { formatMoney } from '../../../core/format'
import { Icon, IconDisc, Num, type IconName } from '../../kit'
import type { Commission } from '../../queries'
import { ratePercentText } from './model'
import css from './CapsuleOverview.module.css'

// 胶囊界面（ez-theme）在邀请页顶部多出的两块：四格数字与「返佣规则」四步。
// 数据与邀请卡共用同一份佣金概况；经典界面不渲染。
interface Stat {
  icon: IconName
  value: string
  label: string
}

function statsOf(summary: Commission['summary'] | undefined): Stat[] {
  const dash = '—'
  return [
    { icon: 'user', value: summary ? String(summary.invitees) : dash, label: '已注册用户数' },
    { icon: 'card', value: summary ? formatMoney(summary.pending) : dash, label: '确认中的佣金' },
    { icon: 'wallet', value: summary ? formatMoney(summary.total_earned) : dash, label: '累计获得佣金' },
    { icon: 'chart', value: summary && summary.direct_rate_bp > 0 ? `${ratePercentText(summary.direct_rate_bp)}%` : dash, label: '佣金比例' },
  ]
}

const STEPS: readonly { icon: IconName; title: string; desc: (rate: string | null) => string }[] = [
  { icon: 'link', title: '1. 分享', desc: () => '分享邀请链接' },
  { icon: 'plus', title: '2. 注册', desc: () => '好友完成注册' },
  { icon: 'plans', title: '3. 购买', desc: () => '好友购买套餐' },
  { icon: 'gift', title: '4. 返佣', desc: (rate) => (rate ? `获得 ${rate}% 返佣` : '获得佣金') },
]

export function CapsuleOverview({ summary }: { summary: Commission['summary'] | undefined }) {
  const rate = summary && summary.direct_rate_bp > 0 ? ratePercentText(summary.direct_rate_bp) : null
  return (
    <>
      <ul className={css.stats} aria-label="邀请概况">
        {statsOf(summary).map((s) => (
          <li key={s.label} className={css.stat}>
            <IconDisc name={s.icon} tone="brand" />
            <span>
              <Num className={css.val}>{s.value}</Num>
              <small>{s.label}</small>
            </span>
          </li>
        ))}
      </ul>
      <section className={css.rules} aria-label="返佣规则">
        <h2 className={css.rulesH}>返佣规则</h2>
        <ol className={css.steps}>
          {STEPS.map((s) => (
            <li key={s.title}>
              <Icon name={s.icon} size={20} />
              <span>
                <b>{s.title}</b>
                <small>{s.desc(rate)}</small>
              </span>
            </li>
          ))}
        </ol>
      </section>
    </>
  )
}
