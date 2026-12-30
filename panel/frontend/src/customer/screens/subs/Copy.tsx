import { Fragment } from 'react'
import { href } from '../../../core/router'
import { useToast } from '../../../ui'
import {
  Btn,
  Chip,
  Eyebrow,
  Hero,
  Meta,
  Row,
  Rows,
  SectionTitle,
  cx,
} from '../../kit'
import {
  eyebrowText,
  goneHelp,
  goneText,
  isExpiredNow,
  leakSources,
  lowTip,
  metaLine,
  nextUsageText,
  noRenewNote,
  pillText,
  quickFix,
  expiryText,
  renewText,
  resetRow,
  boostRow,
  titleOf,
  trafficPace,
} from '../common/card-text'
import { copyText } from '../../../core/clipboard'
import { leftOf, type Naming } from '../common/purchase'
import { importGuardNote, type Subscription, type SubscriptionLink } from '../common/subscriptions'
import css from './Copy.module.css'
import { nameAction } from './logic'
import { TrafficMeter } from './Meter'
import { PausedNote } from './Paused'
import { UsageWeek } from './UsageWeek'

export interface CopyActions {
  onImport: (sub: Subscription) => void
  onRename: (sub: Subscription) => void
  onRotate: (sub: Subscription) => void
}

export function Copy(props: {
  sub: Subscription
  naming: Naming
  link: SubscriptionLink | undefined
  /** 链接还没读回来：先不说「用不了」 */
  linkPending?: boolean
  /** 站点名（眉标用） */
  site: string
  /** 站点时区（useSiteTimeZone()），日期按它写、与用量柱同一口径；还没读到时退回浏览器本地 */
  timeZone?: string
  actions: CopyActions
  /** 复制链接成功后的回调（页面接上开导入窗口；测试渲染不接） */
  onCopied?: (sub: Subscription) => void
  /** 多份时只显示选中的那份：其余的整块 hidden（浏览器测试靠 hidden 判断看不见） */
  hidden?: boolean
  /** 多份时由切换条控制：给了就加 role="tabpanel" aria-labelledby={tabId} */
  tabId?: string
  /** 多份时才有：把这一份排到页签的最前面 */
  onFront?: () => void
  /** 已经排在最前 */
  isFront?: boolean
}) {
  const { sub, naming, link, linkPending = false, site, timeZone: tz, actions, hidden, tabId, onCopied, onFront, isFront } = props
  const toast = useToast()
  const now = new Date()
  // 订阅导入限时开着：不能自助换新链接（换链接会让已导入的节点全部失效，与防泄露冲突），复制链接时开导入窗口
  const guard = link !== undefined && link.import.mode !== 'off'
  const guardNote = guard ? importGuardNote(link.import) : null

  const expired = isExpiredNow(sub, now)
  const leak = leakSources(sub, link)
  const reset = resetRow(sub, now)
  const boost = boostRow(sub, now)
  const renewBtnText = renewText(sub, now, tz)
  // 本期流量用完：主按钮换成马上能恢复的那个办法（12-23 走查第 2 条），「添加到 App」退成次要
  const fix = !expired && leftOf(sub).left === 0 ? quickFix(sub, now) : null
  // 自己能恢复的暂停：主按钮是提示里的「恢复使用」，一张卡只留一个实心按钮
  const resumeFirst = sub.paused_by === 'system'
  const gone = goneHelp(sub)
  // 已到期、不能续也不能叠加时，「换个套餐」就是恢复使用的主按钮
  const changeMain = !renewBtnText && !(sub.plan_kind === 'one_time' && sub.stackable)
  const tail = naming.tail(sub)
  const showNameNudge = naming.multi && !sub.label

  async function copy() {
    if (!link?.url) return
    const ok = await copyText(link.url)
    if (ok) {
      onCopied?.(sub)
    }
    toast(
      ok ? `已复制「${naming.sn(sub)}」的链接（····${tail}）` : '复制失败，请稍后再试',
      ok ? 'ok' : 'danger',
    )
  }

  return (
    <article
      className={css.copy}
      id={`copy-${sub.id}`}
      data-sub={sub.id}
      hidden={hidden}
      {...(tabId ? { role: 'tabpanel', 'aria-labelledby': tabId } : {})}
    >
      {!expired ? (
        /* A. 生效中的那份 */
        <Hero
          tone="live"
          pill={pillText(sub, now, tz)}
          pillTone={expiryText(sub, now, tz).tone === 'ok' ? 'plain' : 'bad'}
        >
          <Eyebrow className={css.eyebrow}>{eyebrowText(site, sub)}</Eyebrow>
          <div className={css.titleRow}>
            <h2 className={css.title}>{titleOf(sub)}</h2>
            {sub.is_trial && <Chip className={css.trial}>试用</Chip>}
          </div>
          <TrafficMeter sub={sub} pace={trafficPace(sub, now)} />
          {/* 「到期 · 在线设备」按段不断开，只在段与段之间换行（375 宽时不会断成「台设备 / 在线」） */}
          <Meta size="sm" className={css.metaLine}>
            {metaLine(sub, now, tz)
              .split(' · ')
              .map((part, i) => (
                <Fragment key={i}>
                  {i > 0 && ' · '}
                  <span className={css.nowrap}>{part}</span>
                </Fragment>
              ))}
          </Meta>
          {(() => {
            const next = nextUsageText(sub)
            return next ? <Meta size="sm" className={css.nextUsage}>{next}</Meta> : null
          })()}
          {(() => {
            const note = noRenewNote(sub, now)
            return note ? <p className={css.note}>{note}</p> : null
          })()}
          {/* 提示块都排在流量和到期下面：换一种状态，流量数字不挪位 */}
          {sub.paused_by && <PausedNote sub={sub} />}
          {(() => {
            const tip = lowTip(sub, now, tz)
            if (!tip) return null
            return (
              <div className={css.lowTip} role="status">
                <span className={css.tipText}>
                  <b>{tip.title}</b>
                  {tip.text}
                </span>
                {reset?.open && fix !== 'reset' && (
                  <Btn tone="soft" size="sm" href={href('/checkout', { reset: sub.id })}>
                    重置 · {reset.price}
                  </Btn>
                )}
                {boost && fix !== 'boost' && (
                  <Btn tone="soft" size="sm" href={href('/checkout', { boost: sub.id })}>
                    加油包 · {boost.price}
                  </Btn>
                )}
                {sub.changeable && fix !== 'change' && (
                  <a className={css.tipGo} href={href(`/subs/${sub.id}/change`)}>
                    换更大的 ›
                  </a>
                )}
              </div>
            )
          })()}
          {leak !== null && (
            <div className={css.leak}>
              <span>
                近 24 小时有 {leak} 个地方在用，超过 {sub.device_limit} 台的上限，可能泄露了。
                {guard && <>如需换新链接，请到<a href={href('/tickets')}>工单支持</a>联系我们。</>}
              </span>
              {!guard && (
                <Btn tone="danger" size="sm" onClick={() => actions.onRotate(sub)}>
                  换新链接
                </Btn>
              )}
            </div>
          )}
          <div className={css.heroFoot}>
            {fix === 'reset' && reset && (
              <Btn tone="hot" grow href={href('/checkout', { reset: sub.id })}>
                重置本期流量，马上恢复 · {reset.price}
              </Btn>
            )}
            {fix === 'boost' && boost && (
              <Btn tone="hot" grow href={href('/checkout', { boost: sub.id })}>
                加流量，马上恢复 · {boost.price}
              </Btn>
            )}
            {fix === 'change' && (
              <Btn tone="hot" grow href={href(`/subs/${sub.id}/change`)}>
                换更大的，马上恢复
              </Btn>
            )}
            <Btn tone={fix || resumeFirst ? 'soft' : 'hot'} grow={!fix} disabled={!link?.url} onClick={() => actions.onImport(sub)}>
              添加到 App
            </Btn>
            {renewBtnText && (
              <Btn tone="soft" href={href('/checkout', { renew: sub.id })}>
                {renewBtnText}
              </Btn>
            )}
            {sub.plan_kind === 'one_time' && sub.stackable && (
              <Btn tone="soft" href={href('/checkout', { stack: sub.id })}>
                再买同款，叠加上去
              </Btn>
            )}
          </div>
          {!link?.url && !linkPending && (
            <p className={css.note} role="status">
              这一份的链接暂时用不了，请到<a href={href('/tickets')}>工单支持</a>告诉我们。
            </p>
          )}
          {showNameNudge && (
            <div className={css.nudge}>
              <span>起个名字，好分清是谁的</span>
              <Btn tone="soft" size="sm" onClick={() => actions.onRename(sub)}>
                起名字
              </Btn>
            </div>
          )}
        </Hero>
      ) : (
        /* B. 已到期的那份 */
        <Hero tone="off" pill="已到期" pillTone="bad">
          <Eyebrow className={css.eyebrow}>{eyebrowText(site, sub)}</Eyebrow>
          <div className={css.titleRow}>
            <h2 className={css.title}>{titleOf(sub)}</h2>
            {sub.is_trial && <Chip className={css.trial}>试用</Chip>}
          </div>
          <div className={css.gone}>{goneText(sub, now, tz)}</div>
          <Meta className={css.scope}>{gone.note}</Meta>
          {showNameNudge && (
            <div className={css.nudge}>
              <span>起个名字，好分清是谁的</span>
              <Btn tone="soft" size="sm" onClick={() => actions.onRename(sub)}>
                起名字
              </Btn>
            </div>
          )}
          <div className={css.heroFoot}>
            {renewBtnText && (
              <Btn tone="hot" grow href={href('/checkout', { renew: sub.id })}>
                {renewBtnText}
              </Btn>
            )}
            {sub.plan_kind === 'one_time' && sub.stackable && (
              <Btn
                tone={renewBtnText ? 'soft' : 'hot'}
                grow={!renewBtnText}
                href={href('/checkout', { stack: sub.id })}
              >
                再买同款，叠加上去
              </Btn>
            )}
            {sub.changeable && (
              <Btn
                tone={changeMain ? 'hot' : 'soft'}
                grow={changeMain}
                href={href(`/subs/${sub.id}/change`)}
                className={cx(css.twoLine, changeMain && css.twoLineMain)}
              >
                <span>换个套餐</span>
                <small>换成别的，马上恢复</small>
              </Btn>
            )}
            <Btn tone="soft" href={href('/subs/new')}>
              另买一份
            </Btn>
          </div>
        </Hero>
      )}

      {/* 流量：7 天用量图 + 加油包 + 重置本期流量；已到期整组不画 */}
      {!expired && (
        <>
          <SectionTitle as="h3">流量</SectionTitle>
          <Rows>
            <UsageWeek subscriptionId={sub.id} />
            {boost !== null && (
              <Row
                icon="plus"
                title={boost.title}
                sub={boost.sub}
                value={boost.price}
                valueTone="num"
                href={href('/checkout', { boost: sub.id })}
              />
            )}
            {reset !== null &&
              (reset.open ? (
                <Row
                  icon="reset"
                  title={reset.title}
                  sub={reset.sub}
                  value={reset.price}
                  valueTone="num"
                  href={href('/checkout', { reset: sub.id })}
                />
              ) : (
                <Row icon="reset" title={reset.title} sub={reset.sub} value={reset.price} valueTone="num" chevron={false} />
              ))}
          </Rows>
        </>
      )}

      <SectionTitle as="h3">这一份</SectionTitle>
      <Rows>
        <Row
          icon="link"
          title="链接"
          sub={
            link?.url ? (
              <>
                <code className={css.tail}>····{tail}</code>
                {expired ? ` · ${gone.link}` : ` · App 里显示为 ${sub.client_name}`}
              </>
            ) : linkPending ? (
              '正在加载…'
            ) : (
              '还没有链接'
            )
          }
          end={
            link?.url ? (
              <button type="button" className={css.copyBtn} onClick={() => void copy()}>
                复制链接
              </button>
            ) : undefined
          }
        />
        <Row
          icon="chart"
          title="节点和每天用量"
          href={href(`/subs/${sub.id}/detail`)}
        />
        {!expired && sub.changeable && (
          <Row icon="swap" title="换个套餐" href={href(`/subs/${sub.id}/change`)} />
        )}
        {!showNameNudge && <Row icon="edit" title={nameAction(sub)} onClick={() => actions.onRename(sub)} />}
        {/* 不用拖也能换顺序；已经在最前时这一行留着，切页签不跳 */}
        {onFront &&
          (isFront ? (
            <Row icon="updown" title="已排在最前" sub="按住上面的名字左右拖，可以换顺序" />
          ) : (
            <Row icon="updown" title="排到最前" sub="也可以按住上面的名字左右拖" onClick={onFront} />
          ))}
      </Rows>
      {/* 会让所有设备断开的动作单独一块，不和日常操作挨着；后果在弹层里说 */}
      {!expired && link?.url && leak === null && !guard && (
        <Rows className={css.apart}>
          <Row icon="reset" title="换新链接" onClick={() => actions.onRotate(sub)} />
        </Rows>
      )}
      {!expired && guardNote && <p className={css.aside}>{guardNote}</p>}
      {expired && sub.renewable && sub.reset_price !== null && (
        <p className={css.aside}>重置流量要在用着的套餐上办，先续费就能接着用。</p>
      )}
    </article>
  )
}
