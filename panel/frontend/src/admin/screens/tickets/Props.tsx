import type { ReactNode } from 'react'
import { Button, Money, Time } from '../../../ui'
import { currentSubscription, deviceView, isLive, quotaTraffic, subExpiryView, trafficQuota, type Tone } from '../users/logic'
import { liveTarget } from '../users/detail'
import { useUser } from '../users/queries'
import type { TicketDetail } from './queries'
import type { TicketControls } from './Controls'
import { CATEGORY_LABELS, CLOSED_REASON_LABELS, PRIORITY_LABELS, slaLines } from './logic'
import { useNow } from '../../kit'
import css from './Props.module.css'

function Line({ label, tone, children }: { label: string; tone?: Tone; children: ReactNode }) {
  return (
    <div className={css.pr}>
      <dt>{label}</dt>
      <dd className={tone && css[`t_${tone}`]}>{children}</dd>
    </div>
  )
}

/** userHref / orderHref：在工单页上打开用户、关联订单抽屉的链接（地址带 u / o，见 drawer.ts） */
export function Props({ t, controls, userHref, orderHref }: { t: TicketDetail; controls: TicketControls; userHref: string; orderHref: string | null }) {
  const now = useNow()

  return (
    <aside className={css.props} aria-label="工单属性">
      <section>
        <h3>处理</h3>
        <dl>
          <Line label="状态">{controls.status}</Line>
          {t.closed_reason && <Line label="解决方式">{CLOSED_REASON_LABELS[t.closed_reason]}</Line>}
          <Line label="优先级">
            <i className={`${css.pd} ${css[`pd_${t.priority}`]}`} />
            {PRIORITY_LABELS[t.priority]}
            {controls.escalate.available && (
              <Button size="xs" variant="text" className={css.escalate} onClick={controls.escalate.open}>
                升级到 L2
              </Button>
            )}
          </Line>
          <Line label="分类">{CATEGORY_LABELS[t.category]}</Line>
          {slaLines(t, now).map((l) => (
            <Line key={l.label} label={l.label} tone={l.tone === 'ok' ? undefined : l.tone}>
              {l.text}
            </Line>
          ))}
        </dl>
      </section>

      <section>
        <h3>用户</h3>
        <dl>
          <Line label="邮箱">
            <a className={css.link} href={userHref} title={`打开用户详情：${t.user_email}`}>
              {t.user_email}
            </a>
          </Line>
          <UserLines userId={t.user_id} plan={t.user_active_plan} now={now} />
          {t.related_order && orderHref && (
            <Line label="关联订单">
              <a className={`${css.mono} ${css.link}`} href={orderHref}>
                {t.related_order.order_no}
              </a>
            </Line>
          )}
        </dl>
      </section>

      <section>
        <h3>来源</h3>
        <dl>
          <Line label="提单 IP">
            <span className={css.mono}>{t.created_ip ?? '没有记录'}</span>
          </Line>
          <Line label="最后动静"><Time at={t.last_reply_at} now={now} /></Line>
        </dl>
      </section>
    </aside>
  )
}

/**
 * 回工单时最常查的几样：套餐、到期、流量、设备、余额，不用再打开用户抽屉。
 * 取生效中到期最晚的那份（与用户详情页头同一份）；没读到时先写工单自带的套餐名。
 */
function UserLines({ userId, plan, now }: { userId: string; plan: string | undefined; now: Date }) {
  const user = useUser(userId).data
  if (!user) return <Line label="套餐">{plan ?? '无在用套餐'}</Line>
  const sub = liveTarget(user.subscriptions) ?? currentSubscription(user.subscriptions)
  const live = user.subscriptions.filter((s) => isLive(s.status)).length
  const balance = (
    <Line label="余额">
      <Money minor={user.balance} />
    </Line>
  )
  if (!sub) {
    return (
      <>
        <Line label="套餐">无套餐</Line>
        {balance}
      </>
    )
  }
  const expiry = subExpiryView(sub, now)
  const quota = trafficQuota(sub.quotas)
  const traffic = quota && quotaTraffic(quota)
  const devices = deviceView(sub.online_devices, sub.device_limit_override ?? sub.plan_max_devices ?? 0)
  return (
    <>
      <Line label="套餐">
        {sub.plan_name}
        {live > 1 && <span className={css.muted}>等 {live} 份</span>}
      </Line>
      <Line label="到期" tone={expiry.tone}>
        {expiry.text}
      </Line>
      {traffic && (
        <Line label="流量" tone={traffic.tone}>
          <span className="num">{traffic.text}</span>
        </Line>
      )}
      <Line label="设备" tone={devices.tone}>
        <span className="num">{devices.text}</span>
      </Line>
      {balance}
    </>
  )
}
