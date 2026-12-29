// 分销中心的续费弹层：勾选的、按链接的。扣款前先报价：续几份、扣多少、续到哪天、扣完剩多少

import { useMemo, useState } from 'react'
import { formatDate, formatMoney } from '../../../core/format'
import { useDebounced } from '../../../core/useDebounced'
import { href } from '../../../core/router'
import { Money, Reveal, Skeleton, TextArea, useToast } from '../../../ui'
import { Btn, Sheet } from '../../kit'
import { useSiteTimeZone } from '../../queries'
import { endsIntent, useIntentKey } from '../common/intent'
import { useRenew, useRenewQuote, type RenewBody } from './queries'
import { parseLinks, renewUntil } from './logic'
import type { RenewQuote } from './schemas'
import css from './Reseller.module.css'

const LINKS_SETTLE_MS = 400

/** 报价与提交：提交的就是报过价的那一份内容 */
function useRenewal(body: RenewBody | null, onDone: () => void) {
  const toast = useToast()
  const renew = useRenew()
  const key = useIntentKey()
  const quote = useRenewQuote(body)
  // 重算失败时旧报价还在缓存里：不能一边报错一边还让人按旧价确认
  const q = quote.isError ? undefined : quote.data
  const short = q ? Math.max(q.total - q.balance, 0) : 0
  const [failed, setFailed] = useState<{ body: RenewBody; message: string } | null>(null)

  function submit() {
    if (!body || !q || short > 0) return
    setFailed(null)
    renew.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          toast(`已续 ${r.count} 份，扣了 ${formatMoney(r.total)}`)
          onDone()
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          setFailed({ body, message: errorText(e, '没续成，请稍后再试') })
        },
      },
    )
  }

  const error = (failed && failed.body === body ? failed.message : null) ?? (quote.error ? errorText(quote.error, '没算出价格，请稍后再试') : null)
  return { quote: q, short, error, loading: body !== null && quote.isFetching && !q, busy: renew.isPending, ready: q !== undefined && short === 0, submit }
}

function errorText(e: Error, fallback: string): string {
  const f = (e as { fields?: Record<string, string> }).fields
  return f?.links ?? f?.subscription_ids ?? (e.message || fallback)
}

function Quote({ q, short }: { q: RenewQuote; short: number }) {
  const tz = useSiteTimeZone()
  const until = renewUntil(q, (iso) => formatDate(iso, tz))
  return (
    <dl data-slot="renew-quote" className="grid animate-enter gap-3 rounded-2xl bg-muted p-4 text-body text-foreground">
      <div className="flex items-baseline justify-between gap-4">
        <dt className="text-muted-foreground">续 {q.count} 份，共</dt>
        <dd className="text-figure font-semibold">
          <Money minor={q.total} />
        </dd>
      </div>
      <div className="flex justify-between gap-4">
        <dt className="flex-none text-muted-foreground">续到</dt>
        <dd className="text-right tabular-nums">
          {until.main}
          {until.more && <span className="block text-label text-muted-foreground">{until.more}</span>}
        </dd>
      </div>
      {short > 0 ? (
        <div className="flex justify-between gap-4">
          <dt className="text-muted-foreground">余额 {formatMoney(q.balance)}</dt>
          <dd className="text-right font-semibold text-warn">
            还差 {formatMoney(short)}，
            <a className="text-brand" href={href('/wallet')}>
              去充值
            </a>
          </dd>
        </div>
      ) : (
        <div className="flex justify-between gap-4">
          <dt className="text-muted-foreground">扣后余额</dt>
          <dd>
            <Money minor={q.balance - q.total} />
          </dd>
        </div>
      )}
    </dl>
  )
}

function Actions({ r, onClose }: { r: ReturnType<typeof useRenewal>; onClose: () => void }) {
  return (
    <>
      <Btn tone="soft" onClick={onClose}>
        再想想
      </Btn>
      <Btn tone="hot" busy={r.busy} disabled={!r.ready} onClick={r.submit}>
        {r.quote && r.ready ? `续费，扣 ${formatMoney(r.quote.total)}` : '续费'}
      </Btn>
    </>
  )
}

/** 按链接续费：贴好就报价，按钮上直接写扣多少 */
export function LinksSheet({ open, onClose }: { open: boolean; onClose: () => void }) {
  const [text, setText] = useState('')
  const settled = useDebounced(text, LINKS_SETTLE_MS)
  const parsed = useMemo(() => parseLinks(settled), [settled])
  // 还在改的时候不留着上一份内容的报价
  const body = useMemo<RenewBody | null>(
    () => (open && text === settled && 'links' in parsed ? { subscription_ids: [], links: parsed.links, price_id: null } : null),
    [open, text, settled, parsed],
  )
  const r = useRenewal(body, () => {
    setText('')
    onClose()
  })
  const error = text.trim() === '' ? undefined : ((text === settled && 'error' in parsed ? parsed.error : r.error) ?? undefined)

  return (
    <Sheet open={open} onClose={onClose} title="按链接续费" size={480} dismissible={!r.busy} actions={<Actions r={r} onClose={onClose} />}>
      <div className={css.form}>
        <TextArea label="链接" hint="每行一条，按原来买的时长续" rows={6} value={text} onChange={(e) => setText(e.target.value)} error={error} />
        {/* 贴好链接才出现的一块：平滑长出来，不把弹窗一帧撑高 */}
        <Reveal open={r.loading || r.quote !== undefined}>
          {r.loading && <Skeleton height={140} />}
          {r.quote && <Quote q={r.quote} short={r.short} />}
        </Reveal>
      </div>
    </Sheet>
  )
}

export function RenewSheet({ ids, onClose, onDone }: { ids: string[] | null; onClose: () => void; onDone: () => void }) {
  const body = useMemo<RenewBody | null>(() => ids && { subscription_ids: ids, links: [], price_id: null }, [ids])
  const r = useRenewal(body, onDone)
  return (
    <Sheet
      open={ids !== null}
      onClose={onClose}
      title={ids && ids.length > 1 ? `续费 ${ids.length} 份` : '续费这一份'}
      dismissible={!r.busy}
      actions={<Actions r={r} onClose={onClose} />}
    >
      {r.loading && <Skeleton height={140} />}
      {r.quote && <Quote q={r.quote} short={r.short} />}
      {r.error && (
        <p className={css.error} role="alert">
          {r.error}
        </p>
      )}
    </Sheet>
  )
}
