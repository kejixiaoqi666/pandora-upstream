import { ArrowLeft01Icon, ArrowUp01Icon } from '@hugeicons-pro/core-stroke-rounded'
import { HugeiconsIcon } from '@hugeicons/react'
import { Fragment, useEffect, useRef, useState } from 'react'
import { isApiError } from '../../../core/api'
import { errorRef } from '../../../core/error-ref'
import { Button, Empty, Skeleton, Tag } from '../../../ui'
import { Avatar } from '../../kit'
import { useInvalidateTickets, useTicketDetail, type TicketDetail } from './api'
import { AttachmentView } from './AttachmentView'
import { MessageActions } from './MessageActions'
import { Composer } from './Composer'
import { useTicketControls } from './Controls'
import type { TicketDrawer } from './drawer'
import { CATEGORY_LABELS, CLOSED_REASON_LABELS, dayLabel, messageTime, messageView, systemText } from './model'
import { Props } from './Props'
import { TicketDrawers } from './TicketDrawers'
import { useNow } from '../../kit'
import css from './Detail.module.css'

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

export function Detail({ id, backHref, ...dc }: { id: string | null; backHref: string } & DrawerControl) {
  const q = useTicketDetail(id)
  if (id === null) return <Empty bare className={css.detailEmpty} title="选择一张工单" description="对话与状态都在这里处理。" />
  if (q.isPending) {
    return (
      <div className={css.detailSkeleton} role="status" aria-label="加载中">
        <Skeleton width="60%" height={20} />
        <Skeleton width="40%" height={12} />
        <Skeleton height={200} />
      </div>
    )
  }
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
  return <Loaded key={q.data.id} t={q.data} backHref={backHref} {...dc} />
}

function Loaded({ t, backHref, drawer, drawerHref, onDrawer }: { t: TicketDetail; backHref: string } & DrawerControl) {
  const now = useNow()
  const compact = useMediaQuery('(max-width: 1279px)')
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
            <h2>{t.subject}</h2>
            {/* 契约：徽标以 escalated_at 为准，升级后被回复离开 escalated 状态仍然显示 */}
            {t.escalated_at && <Tag tone="warn">已升级</Tag>}
          </div>
          <div className={css.meta}>
            <span className={css.mono}>{t.ticket_no}</span>
            <a href={userHref} title="在这里打开用户详情">
              {t.user_email}
            </a>
            <span>创建于 {messageTime(t.created_at, now)}</span>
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
              <Button
                size="sm"
                variant="secondary"
                disabled={controls.escalate.escalated}
                onClick={controls.escalate.open}
                icon={ArrowUp01Icon}
              >
                {controls.escalate.escalated ? '已升级' : '升级到 L2'}
              </Button>
            </div>
          )}
        </header>
        <Messages t={t} now={now} />
        {/* 换工单时整块重挂：待发的图是传在上一张工单上的，不能带过去 */}
        <Composer key={t.id} ticket={t} />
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

// ---------------------------------------------------------------------------
// 对话流
// ---------------------------------------------------------------------------
function Messages({ t, now }: { t: TicketDetail; now: Date }) {
  const end = useRef<HTMLDivElement>(null)
  const last = t.messages.at(-1)?.id
  // 打开工单与来了新消息时滚到底
  useEffect(() => {
    end.current?.scrollIntoView({ block: 'end' })
  }, [last])

  return (
    <div className={css.thr} role="log" aria-label="对话记录">
      {t.messages.length === 0 && <Empty bare title="还没有消息" description="用户的第一条描述会出现在这里。" />}
      {t.messages.map((m, idx) => {
        const prev = t.messages[idx - 1]
        const showDay = !prev || dayLabel(prev.created_at, now) !== dayLabel(m.created_at, now)
        const v = messageView(m, t.user_email, now)

        if (v.kind === 'system') {
          return (
            <Fragment key={m.id}>
              {showDay && <span className={css.day}>{dayLabel(m.created_at, now)}</span>}
              <div className={css.sys}>
                {systemText(m.body)} · {v.at}
              </div>
            </Fragment>
          )
        }

        const msgKindClass = v.kind === 'user' ? css.msgUser : css.msgAgent

        return (
          <Fragment key={m.id}>
            {showDay && <span className={css.day}>{dayLabel(m.created_at, now)}</span>}
            <div className={`${css.msg} ${msgKindClass}`}>
              <Avatar text={v.who.toUpperCase()} size="sm" />
              <div className={css.msgBody}>
                <div className={css.msgWho}>
                  <span className={css.msgIdentity}><b>{v.who}</b> · {v.at}</span>
                  {m.edited && !m.withdrawn && <span>已编辑</span>}
                  <MessageActions ticketId={t.id} message={m} />
                </div>
                {m.withdrawn ? <div className={css.bb}>客服已撤回这条消息</div> : <>
                  {m.body && <div className={css.bb}>{m.body}</div>}
                  <AttachmentView ticketId={t.id} attachments={m.attachments} />
                </>}
              </div>
            </div>
          </Fragment>
        )
      })}
      <div ref={end} />
    </div>
  )
}
