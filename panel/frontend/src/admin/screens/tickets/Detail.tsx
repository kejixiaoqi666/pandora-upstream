import { ArrowDown01Icon, ArrowLeft01Icon, ArrowUp01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { HugeiconsIcon, type IconSvgElement } from '@hugeicons/react'
import { useEffect, useState } from 'react'
import { isApiError } from '../../../core/api-error'
import { errorRef } from '../../../core/error-ref'
import { Button, Empty, Skeleton, SkeletonView, Tag, Time } from '../../../ui'
import { useInvalidateTickets, useTicketDetail, type TicketDetail } from './queries'
import { Composer } from './Composer'
import { useTicketControls } from './Controls'
import type { TicketDrawer } from './drawer'
import { CATEGORY_LABELS, CLOSED_REASON_LABELS } from './logic'
import { Props } from './Props'
import { Thread } from './Thread'
import { TicketDrawers } from './TicketDrawers'
import { useNow } from '../../kit'
import css from './Detail.module.css'

/** 放不下右栏的宽度：状态、升级挪进对话头 */
const COMPACT = '(max-width: 1279px)'
/** 空着的回复框多高（占位用） */
const COMPOSER_H = 119

function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
    return window.matchMedia(query).matches
  })
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia(query)
    const onChange = () => setMatches(mq.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [query])
  return matches
}

/** 用户 / 订单抽屉：当前开着的、某个抽屉的链接（打开留历史）、换页签或关上（回写地址） */
export type DrawerControl = {
  drawer: TicketDrawer | null
  drawerHref: (d: TicketDrawer) => string
  onDrawer: (d: TicketDrawer | null) => void
}

/** 返回列表、队列里的上一张与下一张；没有就是 null */
type Around = { backHref: string; prevHref: string | null; nextHref: string | null }

export function Detail({ id, ...rest }: { id: string | null } & Around & DrawerControl) {
  const q = useTicketDetail(id)
  if (id === null) return <Empty bare className={css.detailEmpty} title="选择一张工单" description="对话与状态都在这里处理。" />
  if (q.isPending) return <DetailSkeleton />
  if (q.isError) {
    // 契约：工单不存在回 404（CodeNotFound）
    if (isApiError(q.error, 'not_found')) return <Empty bare className={css.detailEmpty} title="工单不存在" description="它可能已被删除，或链接有误。" />
    // 读取失败有排障编号就带上（与 ui/QueryView 同口径，不分 4xx / 5xx）
    const ref = errorRef(q.error)
    return (
      <Empty
        bare
        className={css.detailEmpty}
        title="工单读取失败"
        description={ref ? `${q.error.message}（排障编号 ${ref}）` : q.error.message}
        action={
          <Button size="sm" onClick={() => void q.refetch()}>
            重试
          </Button>
        }
      />
    )
  }
  return <Loaded key={q.data.id} t={q.data} {...rest} />
}

/** 与加载完同一副骨架：对话头、对话、回复框、右栏各占原来的地方，换工单时不会先少一栏再挤回来 */
function DetailSkeleton() {
  const compact = useMediaQuery(COMPACT)
  return (
    <div className={compact ? css.detail : `${css.detail} ${css.withProps}`}>
      <section className={css.conv}>
        <div className={css.head}>
          <div className="mb-2 sm:hidden">
            <Skeleton width={96} height={20} />
          </div>
          <div className={css.titleRow}>
            <Skeleton width="46%" height={28} />
          </div>
          <div className={css.meta}>
            <Skeleton width="32%" height={compact ? 37 : 20} />
          </div>
          {compact && (
            <div className={css.ctl}>
              <Skeleton width={180} height={32} />
            </div>
          )}
        </div>
        <div className="flex min-h-0 flex-1 flex-col justify-end overflow-hidden bg-sunken p-4">
          <SkeletonView shape="thread" rows={4} />
        </div>
        <div className="p-4 pt-2 max-sm:p-2">
          <Skeleton width="100%" height={COMPOSER_H} />
        </div>
      </section>
      {!compact && (
        <aside className="border-l border-border px-4 pt-4" aria-hidden="true">
          <SkeletonView shape="detail" rows={4} />
        </aside>
      )}
    </div>
  )
}

function Loaded({ t, backHref, prevHref, nextHref, drawer, drawerHref, onDrawer }: { t: TicketDetail } & Around & DrawerControl) {
  const now = useNow()
  const compact = useMediaQuery(COMPACT)
  const controls = useTicketControls(t)
  const invalidateTickets = useInvalidateTickets()
  const userHref = drawerHref({ kind: 'user', tab: 'profile' })
  const orderHref = t.related_order ? drawerHref({ kind: 'order', id: t.related_order.id }) : null
  // 关上抽屉：回写地址，再刷新工单（抽屉里可能改了套餐、余额，右栏的套餐要跟上）
  const closeDrawer = () => {
    onDrawer(null)
    void invalidateTickets()
  }

  return (
    <div className={compact ? css.detail : `${css.detail} ${css.withProps}`}>
      <section className={css.conv}>
        <header className={css.head}>
          <a className={css.back} href={backHref}>
            <HugeiconsIcon icon={ArrowLeft01Icon} size={15} strokeWidth={1.8} aria-hidden />
            返回工单列表
          </a>
          <div className={css.titleRow}>
            <h2 title={t.subject}>{t.subject}</h2>
            {/* 契约：徽标以 escalated_at 为准，升级后被回复离开 escalated 状态仍然显示 */}
            {t.escalated_at && <Tag tone="warn">已升级</Tag>}
            <nav className={css.step} aria-label="切换工单">
              <StepLink href={prevHref} label="上一张工单" icon={ArrowUp01Icon} />
              <StepLink href={nextHref} label="下一张工单" icon={ArrowDown01Icon} />
            </nav>
          </div>
          <div className={css.meta}>
            <span className={css.mono}>{t.ticket_no}</span>
            {/* 宽屏右栏有用户一节，邮箱只在那里写 */}
            {compact && <a href={userHref}>{t.user_email}</a>}
            <span>创建于 <Time at={t.created_at} variant="absolute" /></span>
            {compact && (
              <>
                {t.user_active_plan && <span>{t.user_active_plan}</span>}
                <span>{CATEGORY_LABELS[t.category]}</span>
                {t.related_order && orderHref && (
                  <span>
                    关联订单{' '}
                    <a className={css.mono} href={orderHref}>
                      {t.related_order.order_no}
                    </a>
                  </span>
                )}
                {t.closed_reason && <span>{CLOSED_REASON_LABELS[t.closed_reason]}</span>}
              </>
            )}
          </div>
          {compact && (
            <div className={css.ctl}>
              <label className={css.ctlLabel}>
                状态 {controls.status}
              </label>
              {controls.escalate.available && (
                <Button size="sm" variant="secondary" onClick={controls.escalate.open} icon={ArrowUp01Icon}>
                  升级到 L2
                </Button>
              )}
            </div>
          )}
        </header>
        <Thread t={t} now={now} />
        {/* 换工单时整块重挂：待发的图是传在上一张工单上的，不能带过去 */}
        <Composer key={t.id} ticket={t} nextHref={nextHref} />
      </section>
      {!compact && <Props t={t} controls={controls} userHref={userHref} orderHref={orderHref} />}
      {controls.dialogs}
      <TicketDrawers
        drawer={drawer}
        userId={t.user_id}
        now={now}
        onTab={(tab) => onDrawer({ kind: 'user', tab })}
        onClose={closeDrawer}
      />
    </div>
  )
}

/** 没有上一张 / 下一张时留一个灰着的位置，另一个箭头不会跟着挪 */
function StepLink({ href, label, icon }: { href: string | null; label: string; icon: IconSvgElement }) {
  const glyph = <HugeiconsIcon icon={icon} size={16} strokeWidth={1.6} aria-hidden />
  if (!href) return <span className={css.stepOff} aria-hidden="true">{glyph}</span>
  return (
    <a className={css.stepLink} href={href} aria-label={label} title={label}>
      {glyph}
    </a>
  )
}
