import { useId, useState, type KeyboardEvent } from 'react'
import { ApiError } from '../../../core/api'
import { href } from '../../../core/router'
import { ConfirmModal, ImageDraftStrip, QueryView, Tag, TextArea, imageDropHandlers, useImageDrafts, useToast } from '../../../ui'
import { Btn, Icon } from '../../kit'
import { endsIntent, useIntentKey } from '../common/intent'
import { useCloseTicket, useReplyTicket, useTicket, useUploadImage, useWithdrawTicket, type TicketDetail } from './api'
import { MessageImages, MorePanel } from './Images'
import { authorLabel, canClose, canWithdraw, messageText, messageTime, REPLY_MAX, ticketStatus } from './model'
import css from './Tickets.module.css'

export function TicketView({ id, category }: { id: string; category: (code: string) => string }) {
  const ticket = useTicket(id)
  return (
    <article className={css.th}>
      <a href={href('/tickets')} className={css.back}>
        ‹ 全部工单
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
        <div className={css.headMain}>
          <h2 className={css.subject}>{ticket.subject}</h2>
          <div className={css.headMeta}>
            <Tag tone={status.tone}>{status.label}</Tag>
            <span>{category}</span>
            <span className={css.mono}>#{ticket.ticket_no}</span>
            {ticket.related_order && (
              <a href={href(`/orders/${ticket.related_order.id}`)}>关联订单 {ticket.related_order.order_no} ›</a>
            )}
          </div>
        </div>
        <div className={css.acts}>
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
      <ol className={css.msgs} aria-label="工单对话">
        {ticket.messages.map((m) =>
          m.author_kind === 'system' ? (
            <li key={m.id} className={css.system}>
              {m.body} · {messageTime(m.created_at)}
            </li>
          ) : (
            <li key={m.id} className={css.m} data-mine={m.author_kind === 'user' || undefined}>
              <span className={css.who}>
                {m.author_kind === 'agent' && <i aria-hidden="true">客</i>}
                {authorLabel(m)} · {messageTime(m.created_at)}
                {m.edited && !m.withdrawn && ' · 已编辑'}
              </span>
              {messageText(m) && <p className={css.body}>{messageText(m)}</p>}
              {!m.withdrawn && <MessageImages ticketId={ticket.id} attachments={m.attachments} />}
            </li>
          ),
        )}
      </ol>
      {ticket.status === 'resolved' && (
        // 已解决的工单仍可回复（回复会重新打开）；已撤回没有 ✓ 圆标
        <div className={css.thEnd}>
          {ticket.closed_reason === 'withdrawn' ? (
            <b>你撤回了这张工单</b>
          ) : ticket.closed_reason === 'auto_closed' ? (
            <b>这张工单已自动解决</b>
          ) : (
            <>
              <div className={css.ok} aria-hidden="true">
                ✓
              </div>
              <b>这张工单已解决</b>
            </>
          )}
          还有问题，直接在下面回复即可；也可以<a className={css.endLink} href={href('/tickets/new')}>提交新工单</a>
        </div>
      )}
      {ticket.reply_blocked ? (
        <div className={css.thWait}>
          <i aria-hidden="true" />
          已收到你的消息，请等客服回复后再继续发送。
        </div>
      ) : (
        <ReplyBox id={ticket.id} onError={setError} />
      )}
      <ConfirmModal
        open={confirm === 'withdraw'}
        title="撤回工单？"
        body="客服尚未回复，撤回后工单不再处理，不计入处理记录。"
        confirmLabel="撤回工单"
        cancelLabel="再想想"
        tone="danger"
        onConfirm={doWithdraw}
        onCancel={() => setConfirm(null)}
      />
      <ConfirmModal
        open={confirm === 'close'}
        title="问题已经解决了？"
        body="标为已解决后，之后再回复这张工单会重新打开。"
        confirmLabel="已解决"
        cancelLabel="再想想"
        onConfirm={doClose}
        onCancel={() => setConfirm(null)}
      />
    </>
  )
}

function ReplyBox({ id, onError }: { id: string; onError: (message: string | null) => void }) {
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
      className={css.compose}
      {...imageDropHandlers(images)}
      // Esc 收起「+」展开的一行（焦点在「+」或面板里都算）
      onKeyDown={(e) => {
        if (e.key === 'Escape' && more) setMore(false)
      }}
    >
      <ImageDraftStrip drafts={images} />
      <TextArea
        aria-label="补充信息"
        placeholder="补充信息…"
        rows={1}
        fieldClassName={css.grow}
        className={css.input}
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
        className={css.plus}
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
