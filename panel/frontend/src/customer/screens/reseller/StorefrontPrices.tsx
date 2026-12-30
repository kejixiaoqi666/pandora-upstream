// 分销中心「分站」的售价：平时只看，点一档弹出来改这一档，「统一调价」按拿货价加价一次改多档。
// 每次保存当场生效，提示条里能撤销，页面上没有要另存的草稿。

import { useState } from 'react'
import { cn } from '@/lib/utils'
import { isApiError } from '../../../core/api-error'
import { formatMoney } from '../../../core/format'
import { Checkbox, Empty, Input, useToast } from '../../../ui'
import { Btn, Sheet } from '../../kit'
import { money, periodLabel } from '../../shop/logic'
import { useSaveStorefront } from './queries'
import type { StorefrontItem } from './schemas'
import { belowCost, byPlan, checkPrice, markedUp, yuanText } from './storefront-logic'

const PRICE_FORM = 'storefront-price-form'
const BATCH_FORM = 'storefront-batch-form'
/** 没上架的档点开时先填好的加价，也是统一调价的起点 */
const DEFAULT_PCT = 50
const SLIDER_MAX = 150

const nameOf = (i: StorefrontItem) => `${i.plan_name} ${periodLabel(i)}`
/** 撤销时写回去的价：低于拿货价的写不回去（服务端拒收，客户本来也看不到），按没上架 */
const restorable = (i: StorefrontItem) => (belowCost(i) ? null : i.amount)
const OPTION = 'cursor-pointer rounded-lg border px-1 py-2 text-foreground transition-colors'
const optionTone = (on: boolean) => (on ? 'border-brand bg-sunken' : 'border-border hover:border-brand')

interface Editing {
  item: StorefrontItem
  text: string
  error?: string
}
interface Batch {
  pct: string
  chosen: ReadonlySet<string>
  error?: string
}

export function StorefrontPrices({ items, active }: { items: readonly StorefrontItem[]; active: boolean }) {
  const toast = useToast()
  const save = useSaveStorefront()
  const [editing, setEditing] = useState<Editing | null>(null)
  const [batch, setBatch] = useState<Batch | null>(null)
  const on = items.filter((i) => i.amount !== null)
  const off = items.filter((i) => i.amount === null)

  /** 保存这几档；成功给带「撤销」的提示，失败把原因交给弹层显示 */
  async function apply(prices: Record<string, number | null>, done: string, onError: (message: string) => void) {
    const before = Object.fromEntries(items.filter((i) => i.price_id in prices).map((i) => [i.price_id, restorable(i)]))
    try {
      await save.mutateAsync({ prices })
    } catch (e) {
      return onError(errorText(e, items))
    }
    setEditing(null)
    setBatch(null)
    toast(done, 'ok', {
      action: {
        label: '撤销',
        onClick: () =>
          void save.mutateAsync({ prices: before }).then(
            () => toast('已撤销'),
            (e: unknown) => toast(errorText(e, items), 'danger'),
          ),
      },
    })
  }

  return (
    <section className="overflow-hidden rounded-2xl border border-border bg-card" aria-label="分站售价">
      <div className="flex items-center justify-between gap-3 px-4 py-3 sm:px-6">
        <div>
          <h2 className="text-heading font-semibold">售价</h2>
          <p className="text-label text-muted-foreground tabular-nums">
            已上架 {on.length} 档，共 {items.length} 档
          </p>
        </div>
        {items.length > 0 && (
          <Btn size="sm" tone="soft" disabled={!active} onClick={() => setBatch({ pct: String(DEFAULT_PCT), chosen: new Set((on.length > 0 ? on : off).map((i) => i.price_id)) })}>
            统一调价
          </Btn>
        )}
      </div>
      {items.length === 0 ? (
        <Empty className="py-8" title="主站暂时没有在卖的套餐" />
      ) : (
        byPlan(items).map((g) => (
          <div key={g.plan_id} className="grid gap-3 border-t border-border px-4 py-3 sm:px-6 md:grid-cols-[6rem_minmax(0,1fr)] md:items-center">
            <h3 className="text-body font-semibold wrap-anywhere">{g.plan_name}</h3>
            <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
              {g.items.map((i) => (
                <PriceTile key={i.price_id} item={i} disabled={!active} onClick={() => setEditing({ item: i, text: yuanText(i.amount ?? markedUp(i.cost, DEFAULT_PCT)) })} />
              ))}
            </div>
          </div>
        ))
      )}
      <PriceSheet
        editing={editing}
        busy={save.isPending}
        onText={(text) => editing && setEditing({ item: editing.item, text })}
        onClose={() => setEditing(null)}
        onSave={(item, amount) =>
          void apply(
            { [item.price_id]: amount },
            amount === null ? `${nameOf(item)}已下架` : item.amount === null ? `${nameOf(item)}已上架，${money(amount)}` : `${nameOf(item)}改成 ${money(amount)}`,
            (error) => setEditing((cur) => cur && { ...cur, error }),
          )
        }
      />
      <BatchSheet
        batch={batch}
        on={on}
        off={off}
        busy={save.isPending}
        onChange={setBatch}
        onClose={() => setBatch(null)}
        onSave={(prices) => void apply(prices, `已改 ${Object.keys(prices).length} 档`, (error) => setBatch((cur) => cur && { ...cur, error }))}
      />
    </section>
  )
}

/** 服务端把原因标在 prices.<price_id> 上：写出是哪一档 */
function errorText(e: unknown, items: readonly StorefrontItem[]): string {
  const [key, text] = isApiError(e) ? (Object.entries(e.fields)[0] ?? []) : []
  const item = items.find((i) => key === `prices.${i.price_id}`)
  if (text) return item ? `${nameOf(item)}：${text}` : text
  return (e instanceof Error && e.message) || '保存失败，请稍后重试'
}

function PriceTile({ item, disabled, onClick }: { item: StorefrontItem; disabled: boolean; onClick: () => void }) {
  const { amount } = item
  return (
    <button
      type="button"
      disabled={disabled}
      onClick={onClick}
      className={cn(
        'flex min-h-24 cursor-pointer flex-col justify-center rounded-xl border border-border px-3 py-2 text-left tabular-nums transition-colors hover:border-brand hover:bg-sunken disabled:pointer-events-none disabled:opacity-60',
        amount === null && 'border-dashed',
      )}
    >
      <span className="text-label text-muted-foreground">{periodLabel(item)}</span>
      {amount === null ? (
        <span className="text-label text-muted-foreground">没上架</span>
      ) : (
        <>
          <b className="text-heading font-semibold">{money(amount)}</b>
          {belowCost(item) ? <span className="text-label text-destructive">低于拿货价，已停卖</span> : <span className="text-label text-success">赚 {formatMoney(amount - item.cost)}</span>}
        </>
      )}
    </button>
  )
}

/** 弹层「改一档」：填价、加减 1 元或点现成的价，下面一直显示每份赚多少 */
function PriceSheet({ editing, busy, onText, onClose, onSave }: { editing: Editing | null; busy: boolean; onText: (text: string) => void; onClose: () => void; onSave: (item: StorefrontItem, amount: number | null) => void }) {
  const item = editing?.item
  const checked = editing ? checkPrice(editing.item, editing.text) : { error: '' }
  const cents = 'cents' in checked ? checked.cents : null
  const quick = item ? [{ label: '零售价', amount: item.list_amount }, ...[30, 50, 80].map((pct) => ({ label: `加 ${pct}%`, amount: markedUp(item.cost, pct) }))] : []
  return (
    <Sheet
      open={editing !== null}
      onClose={onClose}
      title={item ? nameOf(item) : ''}
      dismissible={!busy}
      footerStart={
        item && item.amount !== null ? (
          <Btn tone="soft" disabled={busy} onClick={() => onSave(item, null)}>
            下架
          </Btn>
        ) : undefined
      }
      actions={
        <Btn type="submit" form={PRICE_FORM} busy={busy} disabled={cents === null || cents === item?.amount}>
          {item?.amount === null ? '上架' : '保存'}
        </Btn>
      }
    >
      {editing && item && (
        <form
          id={PRICE_FORM}
          className="flex flex-col gap-3"
          onSubmit={(e) => {
            e.preventDefault()
            if (!busy && cents !== null && cents !== item.amount) onSave(item, cents)
          }}
        >
          <div className="flex gap-2">
            <Btn tone="soft" aria-label="减 1 元" disabled={cents === null || cents - 100 < item.cost || cents <= 100} onClick={() => cents !== null && onText(yuanText(cents - 100))}>
              −
            </Btn>
            <Input
              fieldClassName="min-w-0 flex-1"
              aria-label="分站售价"
              inputMode="decimal"
              autoComplete="off"
              suffix="元"
              value={editing.text}
              onChange={(e) => onText(e.target.value)}
              onFocus={(e) => e.target.select()}
              aria-invalid={cents === null || undefined}
              data-autofocus
            />
            <Btn tone="soft" aria-label="加 1 元" disabled={cents === null} onClick={() => cents !== null && onText(yuanText(cents + 100))}>
              +
            </Btn>
          </div>
          {/* 报错与利润占同一格，填错时下面的按钮不挪位 */}
          <p className="flex justify-between gap-3 text-label tabular-nums" aria-live="polite">
            <span>拿货 {money(item.cost)}</span>
            {'error' in checked ? <span className="text-right text-destructive">{checked.error}</span> : <b className="font-semibold text-success">每份赚 {formatMoney(checked.cents - item.cost)}</b>}
          </p>
          <div className="grid grid-cols-4 gap-2 tabular-nums">
            {quick.map((q) => (
              <button key={q.label} type="button" aria-pressed={q.amount === cents} className={cn(OPTION, optionTone(q.amount === cents))} onClick={() => onText(yuanText(q.amount))}>
                <span className="block text-label text-muted-foreground">{q.label}</span>
                <b className="font-semibold">{money(q.amount)}</b>
              </button>
            ))}
          </div>
          {editing.error && (
            <p role="alert" className="text-label text-destructive">
              {editing.error}
            </p>
          )}
        </form>
      )}
    </Sheet>
  )
}

/** 弹层「统一调价」：拿货价加百分之几，勾上的档一起改；每一行先看到从多少变到多少 */
function BatchSheet({
  batch,
  on,
  off,
  busy,
  onChange,
  onClose,
  onSave,
}: {
  batch: Batch | null
  on: readonly StorefrontItem[]
  off: readonly StorefrontItem[]
  busy: boolean
  onChange: (next: Batch) => void
  onClose: () => void
  onSave: (prices: Record<string, number>) => void
}) {
  const pct = batch?.pct ? Number(batch.pct) : null
  const chosen = batch?.chosen ?? new Set<string>()
  const all = [...on, ...off]
  const next = (i: StorefrontItem) => markedUp(i.cost, pct ?? 0)
  const changes = pct === null ? [] : all.filter((i) => chosen.has(i.price_id) && next(i) !== i.amount)
  const bad = changes.find((i) => 'error' in checkPrice(i, yuanText(next(i))))
  const pick = (ids: readonly StorefrontItem[], yes: boolean) => {
    if (!batch) return
    const set = new Set(chosen)
    for (const i of ids) {
      if (yes) set.add(i.price_id)
      else set.delete(i.price_id)
    }
    onChange({ pct: batch.pct, chosen: set })
  }
  const label = pct === null ? '填加价比例' : chosen.size === 0 ? '先勾选要改的' : bad ? '有的档超过 ¥10000' : changes.length === 0 ? '价格没有变化' : `保存，改 ${changes.length} 档`
  return (
    <Sheet
      open={batch !== null}
      onClose={onClose}
      title="统一调价"
      dismissible={!busy}
      actions={
        <Btn type="submit" form={BATCH_FORM} busy={busy} disabled={changes.length === 0 || bad !== undefined}>
          {label}
        </Btn>
      }
    >
      {batch && (
        <form
          id={BATCH_FORM}
          className="flex flex-col gap-3"
          onSubmit={(e) => {
            e.preventDefault()
            if (!busy && changes.length > 0 && !bad) onSave(Object.fromEntries(changes.map((i) => [i.price_id, next(i)])))
          }}
        >
          {/* 档多时只滚下面的清单，滑块留在上面看得到效果 */}
          <div className="sticky top-0 z-10 flex flex-col gap-3 bg-card pb-1">
            <p className="text-label">在拿货价上加多少，零头进到整元</p>
            <div className="flex items-center gap-3">
              <input
                type="range"
                min={0}
                max={SLIDER_MAX}
                step={5}
                value={Math.min(pct ?? 0, SLIDER_MAX)}
                onChange={(e) => onChange({ pct: e.target.value, chosen })}
                aria-label="加价比例"
                aria-valuetext={`加 ${pct ?? 0}%`}
                className="h-11 min-w-0 flex-1 cursor-pointer accent-brand"
              />
              <Input
                fieldClassName="w-24"
                aria-label="加价百分比"
                inputMode="numeric"
                autoComplete="off"
                suffix="%"
                value={batch.pct}
                onChange={(e) => /^\d{0,3}$/.test(e.target.value) && onChange({ pct: e.target.value, chosen })}
                onFocus={(e) => e.target.select()}
              />
            </div>
            <div className="flex gap-2 text-label tabular-nums">
              {[
                { name: '已上架', list: on },
                { name: '没上架', list: off },
              ]
                .filter((g) => g.list.length > 0)
                .map((g) => {
                  const every = g.list.every((i) => chosen.has(i.price_id))
                  return (
                    <button key={g.name} type="button" aria-pressed={every} className={cn(OPTION, 'min-h-11 flex-1', optionTone(every))} onClick={() => pick(g.list, !every)}>
                      {g.name} {g.list.length} 档
                    </button>
                  )
                })}
            </div>
          </div>
          <ul className="divide-y divide-border rounded-xl border border-border px-3 text-label tabular-nums">
            {all.map((i) => (
              <li key={i.price_id}>
                <Checkbox
                  className="flex min-h-11 w-full"
                  checked={chosen.has(i.price_id)}
                  onChange={(e) => pick([i], e.target.checked)}
                  label={<BatchRow item={i} next={chosen.has(i.price_id) && pct !== null ? next(i) : null} />}
                />
              </li>
            ))}
          </ul>
          {batch.error && (
            <p role="alert" className="text-label text-destructive">
              {batch.error}
            </p>
          )}
        </form>
      )}
    </Sheet>
  )
}

/** 统一调价的一行：没勾只写现价，勾了写「现价 → 新价」与每份赚多少 */
function BatchRow({ item, next }: { item: StorefrontItem; next: number | null }) {
  const now = item.amount === null ? '没上架' : money(item.amount)
  return (
    <span className="flex min-w-0 flex-1 items-center gap-2 py-2">
      <span className="min-w-0 flex-1 text-foreground wrap-anywhere">{nameOf(item)}</span>
      <span className="text-right">
        {(next === null || (item.amount !== null && next !== item.amount)) && <span>{now}</span>}
        {next !== null && item.amount !== null && next !== item.amount && ' → '}
        {next !== null && <b className="font-semibold text-foreground">{money(next)}</b>}
      </span>
      <span className="w-22 shrink-0 text-right text-success">{next !== null && `赚 ${formatMoney(next - item.cost)}`}</span>
    </span>
  )
}
