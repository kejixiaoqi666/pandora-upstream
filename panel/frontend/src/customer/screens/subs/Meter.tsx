import { BigNumber, Meta, PaceBar, cx } from '../../kit'
import { heroTraffic } from '../common/card-text'
import { isLow } from '../common/purchase'
import css from './Copy.module.css'

/** 剩余流量：大数字、进度条（有 pace 时带均速线）、已用与总量。主卡、「流量不够」页和它们的加载占位都用这一份 */
export function TrafficMeter({ sub, pace = null }: { sub: Parameters<typeof heroTraffic>[0]; pace?: number | null }) {
  const t = heroTraffic(sub)
  if (!t.big || t.ratio === null)
    return (
      <>
        <BigNumber size="lg" className={css.big} value="不限" unit="流量" />
        <Meta className={css.scope}>{sub.plan_kind === 'subscription' ? '每期不限流量' : '不限流量，不清零'}</Meta>
      </>
    )
  const low = isLow(sub)
  const note = [t.bonus && `含送的 ${t.bonus}`, t.bonusNote, t.tail].filter(Boolean).join('，')
  return (
    <>
      <Meta className={css.big}><b>{t.scope}</b></Meta>
      <BigNumber size="lg" className={cx(low && css.bigLow)} value={t.big.value} unit={t.big.unit} />
      <PaceBar left={t.ratio} pace={pace} low={low} />
      <Meta className={cx(css.trafficRow, css.scope)}>
        <span>已用 {t.used}</span>
        <span>共 {t.total}</span>
      </Meta>
      {note && <Meta>{note}</Meta>}
    </>
  )
}
