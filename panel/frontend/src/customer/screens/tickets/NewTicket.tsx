import { useId, useState, type KeyboardEvent } from 'react'
import { ApiError } from '../../../core/api-error'
import { href, navigate } from '../../../core/router'
import { ImageDraftStrip, Input, Select, Skeleton, TextArea, imageDropHandlers, useImageDrafts, useToast } from '../../../ui'
import { Btn, Icon } from '../../kit'
import { endsIntent, useIntentKey } from '../common/intent'
import { orderTitle, useOrder } from '../common/orders'
import { useCategories, useCreateTicket, useRecentOrders, useTicketNotice, useUploadImage } from './queries'
import { ImagePick } from './Images'
import { validateTicket, type TicketErrors } from './logic'
import css from './Tickets.module.css'

/** 分类接口没回来时的选项，与后端 `support/service/rules.go` 的五类同序 */
const FALLBACK_CATEGORIES = [
  { code: 'connect', name: '连不上' },
  { code: 'slow', name: '速度慢' },
  { code: 'billing', name: '支付' },
  { code: 'traffic', name: '流量' },
  { code: 'other', name: '其他' },
]

export function NewTicket({ orderId, immersive }: { orderId: string | null; immersive: boolean }) {
  const toast = useToast()
  const categories = useCategories()
  const notice = useTicketNotice()
  const create = useCreateTicket()
  const upload = useUploadImage(null)
  const images = useImageDrafts(upload.mutateAsync, '提交工单最多带 10 张图片')
  const intentKey = useIntentKey()
  const catId = useId()
  // 分类必选：后端不补默认分类，起始不选，提交前提示
  const [category, setCategory] = useState('')
  const [order, setOrder] = useState(orderId ?? '')
  const [subject, setSubject] = useState('')
  const [body, setBody] = useState('')
  const [errors, setErrors] = useState<TicketErrors & { order?: string; form?: string }>({})

  function submit() {
    const found = validateTicket({ category, subject, body })
    setErrors({ ...found, form: found.category })
    if (found.category || found.subject || found.body) return
    if (images.busy) return setErrors({ form: '图片还在上传，传完再提交' })
    const request = { subject: subject.trim(), category, body: body.trim(), attachment_ids: images.ids, ...(order ? { order_id: order } : {}) }
    create.mutate(
      { body: request, key: intentKey.keyFor(request) },
      {
        onSuccess: (t) => {
          intentKey.reset()
          toast('工单已提交')
          navigate(`/tickets/${t.id}`, { replace: true })
        },
        onError: (e) => {
          if (endsIntent(e)) intentKey.reset()
          const f = e instanceof ApiError ? e.fields : {}
          if (f.subject || f.body || f.order_id || f.category || f.attachment_ids)
            setErrors({ subject: f.subject, body: f.body, order: f.order_id, form: f.category ?? f.attachment_ids })
          else setErrors({ form: e.message || '提交失败，请稍后重试' })
        },
      },
    )
  }

  const cats = categories.data ?? FALLBACK_CATEGORIES
  const pick = (code: string) => {
    setCategory(code)
    setErrors((x) => ({ ...x, form: undefined }))
  }

  // 方向键在分类之间移动并聚焦（radiogroup 约定）
  const onCatsKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const delta = e.key === 'ArrowRight' || e.key === 'ArrowDown' ? 1 : e.key === 'ArrowLeft' || e.key === 'ArrowUp' ? -1 : 0
    if (!delta) return
    e.preventDefault()
    const codes = cats.map((c) => c.code)
    const at = codes.indexOf(category)
    const next = at < 0 ? (delta > 0 ? 0 : codes.length - 1) : (at + delta + codes.length) % codes.length
    pick(codes[next]!)
    e.currentTarget.querySelectorAll<HTMLButtonElement>('[role="radio"]')[next]?.focus()
  }

  return (
    // 打开了新建页（不是宽屏空列表顺带显示的表单）：与会话一样带 data-immersive，手机上外壳藏起底部导航
    <article className={css.th} data-immersive={immersive || undefined}>
      <a href={href('/tickets')} className={css.back}>
        <Icon name="chev" size={24} className={css.backIcon} />
        <span className={css.backText}>全部工单</span>
      </a>
      <div className={css.nf} {...imageDropHandlers(images)}>
        <h2 className={css.nfTitle}>提交新工单</h2>
        {notice.data ? <FormNotice text={notice.data} /> : null}
        <span className={css.lbl} id={catId}>
          问题分类
        </span>
        {categories.isPending ? (
          <Skeleton height={34} width={320} />
        ) : (
          <div className={css.cats} role="radiogroup" aria-labelledby={catId} onKeyDown={onCatsKeyDown}>
            {cats.map((c) => (
              <button key={c.code} type="button" role="radio" aria-checked={category === c.code} className={css.cat} onClick={() => pick(c.code)}>
                {c.name}
              </button>
            ))}
          </div>
        )}
        <div className={css.fields}>
          <OrderPicker value={order} onChange={setOrder} error={errors.order} />
          <Input
            label="标题"
            placeholder="一句话描述问题"
            maxLength={120}
            value={subject}
            error={errors.subject}
            onChange={(e) => {
              setSubject(e.target.value)
              setErrors((x) => ({ ...x, subject: undefined }))
            }}
          />
          <TextArea
            label="详细描述"
            rows={6}
            placeholder="哪个 App、哪个节点、什么时候出现的…"
            maxLength={5000}
            value={body}
            error={errors.body}
            onChange={(e) => {
              setBody(e.target.value)
              setErrors((x) => ({ ...x, body: undefined }))
            }}
          />
          <div className={css.attach}>
            <ImageDraftStrip drafts={images} />
            <ImagePick drafts={images} />
          </div>
        </div>
        {errors.form && (
          <p className={css.error} role="alert">
            {errors.form}
          </p>
        )}
        <div className={css.foot}>
          <Btn tone="hot" busy={create.isPending} onClick={submit}>
            提交
          </Btn>
        </div>
      </div>
    </article>
  )
}

/**
 * 建单前的自查提示卡：首行作标题，其余每行一段（后台按行写，如「1. …」）。
 * 每次打开新建页都展开；收起只在这一次有效，不记住——目的就是每次提交前都看到。
 */
export function FormNotice({ text }: { text: string }) {
  const [open, setOpen] = useState(true)
  const bodyId = useId()
  const lines = text.split('\n').map((l) => l.trim())
  const title = lines[0]
  const rest = lines.slice(1).filter(Boolean)
  return (
    <section className={css.notice} aria-label="提交前请先看">
      <div className={css.noticeHead}>
        <Icon name="help" size={18} className={css.noticeIcon} />
        <strong className={css.noticeTitle}>{title}</strong>
        {rest.length > 0 && (
          <button type="button" className={css.noticeToggle} aria-expanded={open} aria-controls={bodyId} onClick={() => setOpen((v) => !v)}>
            {open ? '收起' : '展开'}
          </button>
        )}
      </div>
      {rest.length > 0 && open && (
        <div id={bodyId} className={css.noticeBody}>
          {rest.map((l, i) => (
            <p key={i}>{l}</p>
          ))}
        </div>
      )}
    </section>
  )
}

/** 关联订单（可选）：最近 20 张；从订单页带进来的订单不在其中时单独取一次拿订单号 */
function OrderPicker({ value, onChange, error }: { value: string; onChange: (id: string) => void; error?: string }) {
  const recent = useRecentOrders()
  const list = recent.data ?? []
  const missing = value && recent.isSuccess && !list.some((o) => o.id === value) ? value : undefined
  const extra = useOrder(missing)
  // 「不关联」是一个可选回的选项，不用 Select 的占位（占位项不可再选）
  const options = [
    { value: '', label: recent.isPending ? '不关联订单（订单读取中…）' : '不关联订单' },
    ...(missing ? [{ value: missing, label: extra.data ? `${extra.data.order_no} · ${orderTitle(extra.data)}` : '订单读取中…' }] : []),
    ...list.map((o) => ({ value: o.id, label: `${o.order_no} · ${orderTitle(o)}` })),
  ]
  return (
    <Select
      label="关联订单（可选）"
      options={options}
      value={value}
      error={error}
      onChange={(e) => onChange(e.target.value)}
    />
  )
}
