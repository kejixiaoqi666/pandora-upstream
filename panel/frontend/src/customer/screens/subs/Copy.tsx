import { href } from '../../../core/router'
import { useToast } from '../../../ui'
import {
  Bar,
  BigNumber,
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
  changeHint,
  eyebrowText,
  goneText,
  heroTraffic,
  isExpiredNow,
  leakSources,
  lowTip,
  metaLine,
  nextUsageText,
  noRenewNote,
  pillText,
  expiryText,
  renewText,
  resetRow,
  boostRow,
  titleOf,
} from '../common/card-text'
import { copyText } from '../../../core/clipboard'
import { isLow, type Naming } from '../common/purchase'
import { importGuardNote, type Subscription, type SubscriptionLink } from '../common/subscriptions'
import css from './Copy.module.css'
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
  /** 站点名（眉标用） */
  site: string
  actions: CopyActions
  /** 复制链接成功后的回调（页面接上开导入窗口；测试渲染不接） */
  onCopied?: (sub: Subscription) => void
  /** 多份时只显示选中的那份：其余的整块 hidden（浏览器测试靠 hidden 判断看不见） */
  hidden?: boolean
  /** 多份时由切换条控制：给了就加 role="tabpanel" aria-labelledby={tabId} */
  tabId?: string
}) {
  const { sub, naming, link, site, actions, hidden, tabId, onCopied } = props
  const toast = useToast()
  const now = new Date()
  // 订阅导入限时开着：不能自助换新链接（换链接会让已导入的节点全部失效，与防泄露冲突），复制链接时开导入窗口
  const guard = link !== undefined && link.import.mode !== 'off'
  const guardNote = guard ? importGuardNote(link.import) : null

  const expired = isExpiredNow(sub, now)
  const leak = leakSources(sub, link)
  const reset = resetRow(sub, now)
  const boost = boostRow(sub, now)
  const renewBtnText = renewText(sub, now)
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
          pill={pillText(sub, now)}
          pillTone={expiryText(sub, now).tone === 'ok' ? 'plain' : 'bad'}
        >
          <Eyebrow className={css.eyebrow}>{eyebrowText(site, sub)}</Eyebrow>
          <div className={css.titleRow}>
            <h2 className={css.title}>{titleOf(sub)}</h2>
            {sub.is_trial && <Chip className={css.trial}>试用</Chip>}
          </div>
          {sub.paused_by && <PausedNote sub={sub} />}
          {(() => {
            const t = heroTraffic(sub)
            return (
              <>
                {t.big && t.ratio !== null ? (
                  <>
                    <Meta className={css.big}><b>{t.scope}</b></Meta>
                    <div className={css.trafficRow}>
                      <BigNumber size="lg" className={cx(isLow(sub) && css.bigLow)} value={t.big.value} unit={t.big.unit} />
                      <Meta>剩余 {t.remainingPct}</Meta>
                    </div>
                    <Bar value={t.ratio} low={isLow(sub)} label="剩余流量" />
                    <Meta className={cx(css.trafficRow, css.scope)}>
                      <span>已用 {t.used}</span>
                      <span>共 {t.total}</span>
                    </Meta>
                    {(t.bonus || t.tail) && (
                      <Meta className={css.scope}>
                        {t.bonus && <>含送的 <b>{t.bonus}</b>，{t.bonusNote}</>}
                        {t.tail}
                      </Meta>
                    )}
                  </>
                ) : (
                  <>
                    <BigNumber size="lg" className={css.big} value="不限" unit="流量" />
                    <Meta className={css.scope}>{sub.plan_kind === 'subscription' ? '每期不限流量' : '不限流量，不清零'}</Meta>
                  </>
                )}
              </>
            )
          })()}
          <Meta size="sm" className={css.metaLine}>{metaLine(sub, now)}</Meta>
          {(() => {
            const next = nextUsageText(sub)
            return next ? <Meta size="sm" className={css.nextUsage}>{next}</Meta> : null
          })()}
          {(() => {
            const note = noRenewNote(sub, now)
            return note ? <p className={css.note}>{note}</p> : null
          })()}
          {(() => {
            const tip = lowTip(sub, now)
            if (!tip) return null
            return (
              <div className={css.lowTip} role="status">
                <span className={css.tipText}>
                  <b>{tip.title}</b>
                  {tip.text}
                </span>
                {reset?.open && (
                  <Btn tone="soft" size="sm" href={href('/checkout', { reset: sub.id })}>
                    重置 · {reset.price}
                  </Btn>
                )}
                {boost && (
                  <Btn tone="soft" size="sm" href={href('/checkout', { boost: sub.id })}>
                    加油包 · {boost.price}
                  </Btn>
                )}
                {sub.changeable && (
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
            <Btn tone="hot" grow disabled={!link?.url} onClick={() => actions.onImport(sub)}>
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
          {!link?.url && (
            <p className={css.note} role="status">
              这一份的链接暂时用不了，所以添加到 App、复制链接都点不了。请到<a href={href('/tickets')}>工单支持</a>告诉我们，会尽快处理。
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
          <div className={css.gone}>{goneText(sub, now)}</div>
          <Meta className={css.scope}>
            节点已经停了。续费后链接不变，App 里更新一次就能接着用。
          </Meta>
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
                tone="soft"
                href={href(`/subs/${sub.id}/change`)}
                className={css.twoLine}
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
                {expired ? ' · 续费后照旧能用，不用重新添加' : ` · App 里显示为 ${sub.client_name}`}
              </>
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
          title="节点"
          sub={expired ? '能看到期前的用量记录' : '能用哪些节点、每天用了多少'}
          href={href(`/subs/${sub.id}/detail`)}
        />
        {!expired && sub.changeable && (
          <Row icon="swap" title="换个套餐" sub={changeHint(sub)} href={href(`/subs/${sub.id}/change`)} />
        )}
        {!showNameNudge && <Row icon="edit" title="备注" onClick={() => actions.onRename(sub)} />}
        {!expired && link?.url && leak === null && !guard && (
          <Row icon="renew" title="换新链接" sub="旧链接立刻失效，App 里要重新添加" onClick={() => actions.onRotate(sub)} />
        )}
      </Rows>
      {!expired && guardNote && <p className={css.aside}>{guardNote}</p>}
      {expired && sub.reset_price !== null && (
        <p className={css.aside}>重置流量要在用着的套餐上办，先续费就能接着用。</p>
      )}
    </article>
  )
}
