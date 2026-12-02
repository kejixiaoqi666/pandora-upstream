import { useMemo, useState, type ChangeEvent } from 'react'
import { isApiError } from '../../../core/api'
import { failureText } from '../../../core/error-ref'
import { formatMoney } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { Input, Segmented, Select, TextArea, useToast } from '../../../ui'
import { Btn, Meta, Num, Sheet } from '../../kit'
import { periodOf, sortPrices, usePlans } from '../common/catalog'
import { endsIntent, useIntentKey } from '../common/intent'
import { fetchAll, useInvalidateReseller, useOpen, useRenew, useSetBrand, type Item, type ResellerMe } from './api'
import { exportItems } from './exportFiles'
import {
  BATCH_MAX,
  BRAND_MAX,
  buildLabels,
  extractLinks,
  LABEL_MAX,
  labelsFromFile,
  openSummary,
  parseCount,
  priceLength,
  resellerUnit,
  type LabelMode,
} from './model'
import css from './Reseller.module.css'

const firstField = (e: unknown) => (isApiError(e) ? Object.values(e.fields)[0] : undefined)

/** 读文件的失败：本机抛的原因（文件太大等）原样显示；接口错误才走 failureText（5xx 带排障编号） */
const fileReadText = (e: unknown) => {
  if (isApiError(e)) return failureText(e, '读不了这个文件')
  return e instanceof Error && e.message ? e.message : '读不了这个文件'
}

/** 读上传的文本文件（txt、csv）；太大的不读 */
async function readText(e: ChangeEvent<HTMLInputElement>): Promise<string | null> {
  const file = e.target.files?.[0]
  e.target.value = ''
  if (!file) return null
  if (file.size > 2 * 1024 * 1024) throw new Error('文件太大了（最多 2MB）')
  return file.text()
}

// ---------------------------------------------------------------------------
// 开一批：同一个套餐、同一个时长、N 份；备注可不写、按序号、逐行填（可从文件读）
// ---------------------------------------------------------------------------
export function OpenSheet({ open, me, onClose }: { open: boolean; me: ResellerMe; onClose: () => void }) {
  const api = useApi()
  const toast = useToast()
  const plans = usePlans()
  const openBatch = useOpen()
  const intent = useIntentKey()
  const invalidate = useInvalidateReseller()
  const buyable = useMemo(() => (plans.data ?? []).filter((p) => p.allow_new_purchase && p.prices.length > 0), [plans.data])
  const [planId, setPlanId] = useState('')
  const [priceId, setPriceId] = useState('')
  const [countText, setCountText] = useState('10')
  const [mode, setMode] = useState<LabelMode>('none')
  const [prefix, setPrefix] = useState('')
  const [lines, setLines] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [done, setDone] = useState<{ ids: string[]; total: number } | null>(null)
  const [exporting, setExporting] = useState(false)

  const plan = buyable.find((p) => p.id === planId) ?? buyable[0]
  const prices = plan ? sortPrices(plan.prices) : []
  const price = prices.find((p) => p.id === priceId) ?? prices[0]
  const unit = price ? resellerUnit(price.unit_amount, me.discount_bp) : 0
  const parsedCount = parseCount(countText)
  const count = 'count' in parsedCount ? parsedCount.count : 0
  const sum = openSummary(unit, count, me.balance)

  const close = () => {
    if (openBatch.isPending) return
    setDone(null)
    setError(null)
    onClose()
  }

  const submit = () => {
    if (!plan || !price) return setError('没有能开的套餐')
    if ('error' in parsedCount) return setError(parsedCount.error)
    const labels = buildLabels(mode, count, prefix, lines)
    if ('error' in labels) return setError(labels.error)
    if (sum.short > 0) return setError(`余额不够：还差 ${formatMoney(sum.short)}，先充值`)
    setError(null)
    const body = { plan_id: plan.id, price_id: price.id, count, labels: labels.labels }
    openBatch.mutate(
      { body, key: intent.keyFor(body) },
      {
        onSuccess: (r) => {
          intent.reset()
          setDone({ ids: r.subscription_ids, total: r.total })
          void invalidate()
        },
        onError: (e) => {
          if (endsIntent(e)) intent.reset()
          setError(firstField(e) ?? failureText(e, '开通失败，请稍后重试'))
        },
      },
    )
  }

  const exportBatch = async (kind: 'txt' | 'csv') => {
    if (!done) return
    setExporting(true)
    try {
      const want = new Set(done.ids)
      const items = (await fetchAll(api, { q: '', state: '' })).filter((i) => want.has(i.id))
      if (!exportItems(items, kind)) toast('这批还没有能用的链接：站点还没配好分销域名，请联系客服')
    } catch (e) {
      toast(failureText(e, '导出失败，请稍后重试'))
    } finally {
      setExporting(false)
    }
  }

  if (done) {
    return (
      <Sheet
        open={open}
        onClose={close}
        title="开好了"
        actions={
          <>
            <Btn tone="soft" busy={exporting} onClick={() => void exportBatch('csv')}>
              导出表格
            </Btn>
            <Btn tone="hot" busy={exporting} onClick={() => void exportBatch('txt')}>
              导出链接
            </Btn>
          </>
        }
      >
        <Meta>
          开了 <b>{done.ids.length}</b> 份，从余额扣了 <b>{formatMoney(done.total)}</b>。每一份都是「待激活」，客户第一次在 App 里用时才开始计时；你自己在 App 里试用也会开始计时。
          <br />
          「导出链接」是一行一条的纯文本，可以直接在发卡网批量添加卡密；「导出表格」带备注、到期与流量，留着自己对账。
        </Meta>
      </Sheet>
    )
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="开一批"
      size={520}
      dismissible={!openBatch.isPending}
      actions={
        <Btn tone="hot" busy={openBatch.isPending} disabled={!plan || !price} onClick={submit}>
          {count > 0 ? (
            <>
              开 {count} 份 · <Num>{formatMoney(sum.total)}</Num>
            </>
          ) : (
            '开通'
          )}
        </Btn>
      }
    >
      <div className={css.sheet}>
        {plans.isPending ? (
          <Meta>正在读取套餐…</Meta>
        ) : buyable.length === 0 ? (
          <Meta>现在没有能开的套餐。</Meta>
        ) : (
          <>
            <Select
              label="套餐"
              value={plan?.id ?? ''}
              onChange={(e) => {
                setPlanId(e.target.value)
                setPriceId('')
              }}
              options={buyable.map((p) => ({ value: p.id, label: p.name }))}
            />
            <Select
              label="买多久"
              value={price?.id ?? ''}
              onChange={(e) => setPriceId(e.target.value)}
              options={prices.map((p) => ({
                value: p.id,
                label: `${priceLength(p, periodOf(p))} · ${formatMoney(resellerUnit(p.unit_amount, me.discount_bp))}（零售 ${formatMoney(p.unit_amount)}）`,
              }))}
            />
            <Input label="开几份" mono inputMode="numeric" value={countText} onChange={(e) => setCountText(e.target.value.replace(/\D/g, ''))} hint={`一次 1–${BATCH_MAX} 份，每天最多新开 ${me.daily_limit} 份`} />
            <div className={css.field}>
              <span className={css.fieldLabel}>备注（只有你看得到，最多 {LABEL_MAX} 字）</span>
              <Segmented<LabelMode>
                size="sm"
                label="备注"
                value={mode}
                onChange={setMode}
                options={[
                  { value: 'none', label: '不写' },
                  { value: 'seq', label: '按序号' },
                  { value: 'lines', label: '一行一个' },
                ]}
              />
            </div>
            {mode === 'seq' && (
              <Input label="前缀" placeholder="如 A11-" value={prefix} onChange={(e) => setPrefix(e.target.value)} hint={`会写成 ${prefix.trim()}${String(1).padStart(String(count || 1).length, '0')}、${prefix.trim()}${String(2).padStart(String(count || 1).length, '0')}…`} />
            )}
            {mode === 'lines' && (
              <>
                <TextArea label="每行一个备注" rows={5} value={lines} onChange={(e) => setLines(e.target.value)} placeholder={'订单 1001\n订单 1002'} hint="可以是发卡网的订单号；空行就是那一份不写备注" />
                <label className={css.fileBtn}>
                  从文件读（txt 或 csv 的第一列）
                  <input
                    type="file"
                    accept=".txt,.csv,text/plain,text/csv"
                    className={css.fileInput}
                    onChange={(e) =>
                      void readText(e)
                        .then((t) => t !== null && setLines(labelsFromFile(t)))
                        .catch((err: unknown) => setError(fileReadText(err)))
                    }
                  />
                </label>
              </>
            )}
            <Meta size="sm">
              单价 <b>{formatMoney(unit)}</b>，{sum.text}；当前余额 {formatMoney(me.balance)}。余额不够或超过今天的份数时整批不开、不扣钱。
            </Meta>
          </>
        )}
        {error && (
          <p className={css.error} role="alert">
            {error}
          </p>
        )}
      </div>
    </Sheet>
  )
}

// ---------------------------------------------------------------------------
// 续费：勾选的几份，或粘贴 / 上传链接（发卡网导出的卡密表也行）；每份按原来买的时长续一次
// ---------------------------------------------------------------------------
export type RenewTarget = { kind: 'ids'; items: Item[] } | { kind: 'links' }

export function RenewSheet({ target, onClose, onDone }: { target: RenewTarget | null; onClose: () => void; onDone: () => void }) {
  const toast = useToast()
  const renew = useRenew()
  const intent = useIntentKey()
  const invalidate = useInvalidateReseller()
  const [text, setText] = useState('')
  const [error, setError] = useState<string | null>(null)
  const links = useMemo(() => extractLinks(text), [text])
  const ids = target?.kind === 'ids' ? target.items.map((i) => i.id) : []
  const n = target?.kind === 'ids' ? ids.length : links.length

  const close = () => {
    if (renew.isPending) return
    setText('')
    setError(null)
    onClose()
  }

  const submit = () => {
    if (n === 0) return setError('没有找到链接：粘贴链接，或选一个 txt / csv 文件')
    if (n > BATCH_MAX) return setError(`一次最多续 ${BATCH_MAX} 份，现在有 ${n} 份`)
    setError(null)
    const body = target?.kind === 'ids' ? { subscription_ids: ids, links: [] } : { subscription_ids: [], links }
    renew.mutate(
      { body, key: intent.keyFor(body) },
      {
        onSuccess: (r) => {
          intent.reset()
          toast(`已续 ${r.count} 份，从余额扣了 ${formatMoney(r.total)}`)
          setText('')
          void invalidate()
          onDone()
        },
        onError: (e) => {
          if (endsIntent(e)) intent.reset()
          setError(firstField(e) ?? failureText(e, '续费失败，请稍后重试'))
        },
      },
    )
  }

  const one = target?.kind === 'ids' && target.items.length === 1 ? target.items[0] : undefined
  return (
    <Sheet
      open={target !== null}
      onClose={close}
      title={one ? `续费「${one.label || '这一份'}」` : '续费'}
      dismissible={!renew.isPending}
      actions={
        <Btn tone="hot" busy={renew.isPending} onClick={submit}>
          {n > 0 ? `续 ${n} 份` : '续费'}
        </Btn>
      }
    >
      <div className={css.sheet}>
        {target?.kind === 'links' && (
          <>
            <TextArea
              label="要续的链接"
              rows={6}
              value={text}
              onChange={(e) => setText(e.target.value)}
              placeholder="一行一条；直接粘贴发卡网导出的卡密也行"
              hint={links.length > 0 ? `找到 ${links.length} 条链接` : '会自动从文字里找出链接'}
            />
            <label className={css.fileBtn}>
              从文件读（txt 或 csv）
              <input
                type="file"
                accept=".txt,.csv,text/plain,text/csv"
                className={css.fileInput}
                onChange={(e) =>
                  void readText(e)
                    .then((t) => t !== null && setText(t))
                    .catch((err: unknown) => setError(fileReadText(err)))
                }
              />
            </label>
          </>
        )}
        <Meta size="sm">
          <p className={css.rulesLead}>每份按原来买的时长、现在的分销价续一次，从余额扣，链接不变。以买 1 个月为例：</p>
          <ul className={css.rules}>
            <li>
              <b>客户还没用过</b>：时长叠上去，一共 2 个月，从客户第一次用开始算
            </li>
            <li>
              <b>客户在用</b>：从原来的到期日往后加 1 个月，剩下的天数不浪费。比如还剩 20 天，续完是 20 天再加 1 个月
            </li>
            <li>
              <b>已经到期</b>：从续费这一刻起重新算 1 个月；到期超过 30 天就续不了了
            </li>
          </ul>
          <p className={css.rulesLead}>流量每个月给一份，到下个月再给新的一份，这个月剩下的流量不会变多。有认不出的链接、或余额不够时整批不续、不扣钱。</p>
        </Meta>
        {error && (
          <p className={css.error} role="alert">
            {error}
          </p>
        )}
      </div>
    </Sheet>
  )
}

// ---------------------------------------------------------------------------
// 品牌名：客户 App 里显示的名字（空 = 用套餐名）
// ---------------------------------------------------------------------------
export function BrandSheet({ open, current, onClose }: { open: boolean; current: string; onClose: () => void }) {
  const toast = useToast()
  const save = useSetBrand()
  const invalidate = useInvalidateReseller()
  const [value, setValue] = useState(current)
  const [error, setError] = useState<string | undefined>()

  const submit = () => {
    const v = value.trim()
    if ([...v].length > BRAND_MAX) return setError(`品牌名最多 ${BRAND_MAX} 个字`)
    save.mutate(v, {
      onSuccess: () => {
        toast(v ? '品牌名已保存，客户下次更新时生效' : '已清空，客户 App 里会显示套餐名')
        void invalidate()
        onClose()
      },
      onError: (e) => setError(firstField(e) ?? failureText(e, '保存失败，请稍后重试')),
    })
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="品牌名"
      dismissible={!save.isPending}
      actions={
        <Btn tone="hot" busy={save.isPending} onClick={submit}>
          保存
        </Btn>
      }
    >
      <div className={css.sheet}>
        <Input label="品牌名" placeholder="如：星河加速" value={value} onChange={(e) => setValue(e.target.value)} error={error} maxLength={BRAND_MAX} />
        <Meta size="sm">客户在 App 里看到的就是这个名字，看不到我们的站点名与网址。留空就显示套餐名。</Meta>
      </div>
    </Sheet>
  )
}
