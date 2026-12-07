import { useEffect, useId, useRef, useState, type KeyboardEvent } from 'react'
import { ApiError } from '../../../core/api-error'
import { systemText } from '../../../core/ticket-text'
import { href } from '../../../core/router'
import { ConfirmModal, ImageDraftStrip, QueryView, Tag, TextArea, imageDropHandlers, useImageDrafts, useToast } from '../../../ui'
import { Btn, Icon } from '../../kit'
import { endsIntent, useIntentKey } from '../common/intent'
import { useCloseTicket, useReplyTicket, useTicket, useUploadImage, useWithdrawTicket, type TicketDetail } from './queries'
import { MessageImages, MorePanel } from './Images'
import { authorLabel, canClose, canWithdraw, clockTime, lostMessage, messageText, messageTime, REPLY_MAX, threadItems, ticketStatus } from './logic'
import css from './Tickets.module.css'
import threadCss from './Thread.module.css'

export function TicketView({ id, category, immersive }: { id: string; category: (code: string) => string; immersive: boolean }) {
  const ticket = useTicket(id)
  return (
    // data-immersive：打开了某张工单（不是列表页顺带显示的第一张），外壳在手机上据此藏起底部导航；会话铺满整屏（微信式）
    <article className={css.th} data-immersive={immersive || undefined}>
      <a href={href('/tickets')} className={css.back}>
        <Icon name="chev" size={24} className={css.backIcon} />
        <span className={css.backText}>全部工单</span>
      </a>
      <QueryView query={ticket} rows={4} empty={null}>
        {(t) => <Thread ticket={t} category={category(t.category)} />}
      </QueryView>
    </article>
  )
}

function Thread({ ticket, category }: { ticket: TicketDetail; category: string }) {
  const toast = useToast()
  const status = ticketStatus(ticket)
  const close = useCloseTicket(ticket.id)
  const withdraw = useWithdrawTicket(ticket.id)
  const closeKey = useIntentKey()
  const [confirm, setConfirm] = useState<'close' | 'withdraw' | null>(null)
  const [error, setError] = useState<string | null>(null)
  const items = threadItems(ticket.messages)
  const msgs = useRef<HTMLOListElement>(null)
  const last = ticket.messages.at(-1)?.id
  const atEnd = useRef(true)
  // 打开和来了新消息都落到最后一条。只滚对话区自己：scrollIntoView 会连页面一起滚
  useEffect(() => {
    const el = msgs.current
    if (el) el.scrollTop = el.scrollHeight
    atEnd.current = true
  }, [last])
  // 对话区变矮（键盘弹起、输入框变高、加了待发图）时，原本停在底部的仍停在底部
  useEffect(() => {
    const el = msgs.current
    if (!el) return
    const ro = new ResizeObserver(() => {
      if (atEnd.current) el.scrollTop = el.scrollHeight
    })
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  async function doClose() {
    try {
      await close.mutateAsync(closeKey.keyFor({ close: ticket.id }))
      closeKey.reset()
      toast('感谢反馈，工单已标为已解决')
    } catch (e) {
      if (endsIntent(e)) closeKey.reset()
      setError(e instanceof Error ? e.message : '关闭失败，请稍后重试')
    }
    setConfirm(null)
  }

  async function doWithdraw() {
    try {
      await withdraw.mutateAsync()
      toast('工单已撤回')
    } catch (e) {
      setError(e instanceof Error ? e.message : '撤回失败，请稍后重试')
    }
    setConfirm(null)
  }

  return (
    <>
      <header className={css.head}>
        <div className={threadCss.headMain}>
          <h2 className={threadCss.subject}>{ticket.subject}</h2>
          <div className={threadCss.headMeta}>
            <Tag tone={status.tone}>{status.label}</Tag>
            <span>{category}</span>
            {ticket.related_order && (
              <a href={href(`/orders/${ticket.related_order.id}`)}>关联订单 {ticket.related_order.order_no} ›</a>
            )}
          </div>
        </div>
        <div className={threadCss.acts}>
          {canWithdraw(ticket) && (
            <Btn tone="soft" size="sm" onClick={() => setConfirm('withdraw')}>
              撤回
            </Btn>
          )}
          {canClose(ticket) && (
            <Btn tone="soft" size="sm" onClick={() => setConfirm('close')}>
              问题已解决
            </Btn>
          )}
        </div>
      </header>
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
      <ol
        ref={msgs}
        className={threadCss.msgs}
        aria-label="工单对话"
        onScroll={(e) => {
          const el = e.currentTarget
          atEnd.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40
        }}
      >
        {items.map((it) =>
          it.kind === 'day' ? (
            <li key={it.key} className={threadCss.day} aria-hidden="true">
              <span>{it.label}</span>
            </li>
          ) : it.kind === 'system' ? (
            <li key={it.key} className={threadCss.system}>
              {systemText(it.m.body)} · {clockTime(it.m.created_at)}
            </li>
          ) : (
            <li key={it.key} className={css.m} data-mine={it.m.author_kind === 'user' || undefined} data-head={it.head || undefined}>
              {it.head ? (
                // 日期已在分隔线上，这里只写时分；自己的消息靠右，不再写「我」（读屏照念）
                <span className={threadCss.who}>
                  {it.m.author_kind === 'user' ? <span className={threadCss.srOnly}>{authorLabel(it.m)} · </span> : `${authorLabel(it.m)} · `}
                  {clockTime(it.m.created_at)}
                  {it.m.edited && !it.m.withdrawn && ' · 已编辑'}
                </span>
              ) : (
                // 组内后续的消息不再写「谁 · 时间」，读屏仍念出来
                <span className={threadCss.srOnly}>
                  {authorLabel(it.m)} · {messageTime(it.m.created_at)}
                </span>
              )}
              {messageText(it.m) && (
                <p className={css.body} data-withdrawn={it.m.withdrawn || undefined}>
                  {messageText(it.m)}
                </p>
              )}
              {lostMessage(it.m) && (
                <p className={css.body} data-lost>
                  <Icon name="image" size={15} />
                  图片已失效
                </p>
              )}
              {!it.m.withdrawn && <MessageImages ticketId={ticket.id} attachments={it.m.attachments} />}
            </li>
          ),
        )}
      </ol>
      {ticket.reply_blocked ? (
        <div className={threadCss.thWait}>
          <i aria-hidden="true" />
          等客服回复后可继续发送
        </div>
      ) : (
        <ReplyBox id={ticket.id} reopen={ticket.status === 'resolved'} onError={setError} />
      )}
      <ConfirmModal
        open={confirm === 'withdraw'}
        title="撤回工单？"
        body="撤回后客服不再处理。"
        confirmLabel="撤回工单"
        cancelLabel="再想想"
        tone="danger"
        onConfirm={doWithdraw}
        onCancel={() => setConfirm(null)}
      />
      <ConfirmModal
        open={confirm === 'close'}
        title="问题已经解决了？"
        body="之后再回复会重新打开。"
        confirmLabel="已解决"
        cancelLabel="再想想"
        onConfirm={doClose}
        onCancel={() => setConfirm(null)}
      />
    </>
  )
}

function ReplyBox({ id, reopen, onError }: { id: string; reopen: boolean; onError: (message: string | null) => void }) {
  const reply = useReplyTicket(id)
  const upload = useUploadImage(id)
  const images = useImageDrafts(upload.mutateAsync)
  const intentKey = useIntentKey()
  const [text, setText] = useState('')
  const [fieldError, setFieldError] = useState<string | null>(null)
  const [more, setMore] = useState(false)
  const moreId = useId()
  const canSend = Boolean(text.trim()) || images.ids.length > 0
  // 微信式：没内容时只有「+」，打了字或加了图才出「发送」
  const hasContent = Boolean(text.trim()) || images.drafts.some((d) => d.status !== 'failed')

  function send() {
    const body = text.trim()
    // 带图时正文可以为空（与后端 normalizeReplyBody 同口径）
    if (!canSend || reply.isPending) return
    if (images.busy) return setFieldError('图片还在上传，传完再发')
    if ([...body].length > REPLY_MAX) return setFieldError(`最多 ${REPLY_MAX} 字`)
    const request = { body, attachment_ids: images.ids }
    reply.mutate(
      { body: request, key: intentKey.keyFor({ id, ...request }) },
      {
        onSuccess: () => {
          intentKey.reset()
          setText('')
          images.clear()
          setFieldError(null)
          onError(null)
        },
        onError: (e) => {
          if (endsIntent(e)) intentKey.reset()
          const field = e instanceof ApiError ? (e.fields.body ?? e.fields.attachment_ids) : undefined
          if (field) setFieldError(field)
          else onError(e.message || '发送失败，请稍后重试')
        },
      },
    )
  }

  // Enter 发送、Shift+Enter 换行；输入法组字时的回车是选词，不是发送
  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      send()
    }
  }

  return (
    <div
      className={threadCss.compose}
      {...imageDropHandlers(images)}
      // Esc 收起「+」展开的一行（焦点在「+」或面板里都算）
      onKeyDown={(e) => {
        if (e.key === 'Escape' && more) setMore(false)
      }}
    >
      <ImageDraftStrip drafts={images} />
      <TextArea
        aria-label="回复客服"
        // 已解决的工单仍可回复，占位字说明回复会重新打开，不另写一句
        placeholder={reopen ? '回复客服即重新打开…' : '回复客服…'}
        rows={1}
        fieldClassName={threadCss.grow}
        className={threadCss.input}
        value={text}
        error={fieldError ?? undefined}
        onChange={(e) => {
          setText(e.target.value)
          setFieldError(null)
        }}
        onKeyDown={onKeyDown}
        onFocus={() => setMore(false)}
      />
      <button
        type="button"
        className={threadCss.plus}
        aria-label="发图片"
        aria-expanded={more}
        aria-controls={moreId}
        data-open={more || undefined}
        onClick={() => setMore((v) => !v)}
      >
        <Icon name="plus" size={22} />
      </button>
      {hasContent && (
        <Btn busy={reply.isPending || images.busy} onClick={send}>
          发送
        </Btn>
      )}
      {more && <MorePanel id={moreId} drafts={images} onClose={() => setMore(false)} />}
    </div>
  )
}
