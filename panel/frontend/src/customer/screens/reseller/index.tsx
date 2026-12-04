import { useState } from 'react'
import { formatMoney } from '../../../core/format'
import { Checkbox, DangerConfirm, Empty, Input, Pager, Segmented, Skeleton, Tag, TextArea, useToast } from '../../../ui'
import { BigNumber, Btn, Meta, Num, Rows, Row, SectionTitle, Sheet } from '../../kit'
import { useResellerMe, type ResellerMe } from '../../queries'
import { LoadError } from '../common/Blocks'
import { usePlans } from '../common/catalog'
import { copyText } from '../common/clients'
import { formatDate } from '../common/traffic'
import { endsIntent, useIntentKey } from '../common/intent'
import { periodLabel } from '../common/purchase'
import {
  PAGE_SIZE,
  useApply,
  useDestroy,
  useDestroyPreview,
  useOpen,
  usePlanChoices,
  useRenew,
  useResellerList,
  useRotate,
  useSetBrand,
  useUsageDigest,
  type ListFilter,
} from './api'
import { ExportSheet, type ExportSource } from './Export'
import { AccountsBanner, AllLinksSheet, StatsPanel } from './Insights'
import {
  BATCH_MAX,
  BRAND_MAX,
  STATE_TEXT,
  STATE_TONE,
  destroyConsequence,
  discountText,
  isPicked,
  itemActions,
  NO_SELECTION,
  pickedCount,
  togglePick,
  type Selection,
  linkTail,
  parseLinks,
  parseOpen,
  resellerUnitPrice,
  trafficText,
} from './model'
import type { ResellerItem, ResellerState } from './schemas'
import css from './Reseller.module.css'

// 分销中心（#/reseller）：还不是分销商时是申请；是分销商时是总览（余额、折扣、今天能开几份、各状态份数、品牌名）、
// 批量开、按链接续费、名下分销订阅列表（勾选续费、用量摘要、换链接、先预估再销毁）。
// 入口只在后台开了分销时显示（外框按 useResellerEntry 过滤）；直接打开地址时按总览接口的状态画。
export default function Reseller() {
  const me = useResellerMe()
  if (me.isError) return <LoadError error={me.error} what="分销中心" onRetry={() => void me.refetch()} />
  if (me.isPending) return <Skeleton height={180} radius="var(--radius-lg)" />
  const d = me.data
  if (d.status === '') return d.enabled ? <Apply me={d} /> : <Empty title="分销暂未开放" description="开放后会在这里提交申请。" />
  return <Center me={d} />
}

// ---------------------------------------------------------------------------
// 申请：最近一条待审时只显示「审核中」；驳回的给原因并可再申请
// ---------------------------------------------------------------------------
function Apply({ me }: { me: ResellerMe }) {
  const toast = useToast()
  const apply = useApply()
  const [contact, setContact] = useState('')
  const [channel, setChannel] = useState('')
  const [volume, setVolume] = useState('')
  const [errors, setErrors] = useState<Record<string, string>>({})
  const app = me.application

  if (app?.status === 'pending') {
    return (
      <section className={css.card} aria-label="申请进度">
        <Tag tone="brand">审核中</Tag>
        <h2 className={css.h}>申请已提交，等待人工审核</h2>
        <Meta>
          提交于 <b>{formatDate(app.created_at)}</b>。通过后刷新这一页就能开订阅。
        </Meta>
      </section>
    )
  }

  function submit() {
    if (contact.trim() === '') {
      setErrors({ contact: '联系方式要填 1–100 个字' })
      return
    }
    setErrors({})
    apply.mutate(
      { contact: contact.trim(), channel: channel.trim(), expected_volume: volume.trim() },
      {
        onSuccess: () => toast('申请已提交，等待审核'),
        onError: (e) => {
          const fields = (e as { fields?: Record<string, string> }).fields
          setErrors(fields && Object.keys(fields).length > 0 ? fields : { form: e.message || '提交失败，请稍后重试' })
        },
      },
    )
  }

  return (
    <section className={css.card} aria-label="申请成为分销商">
      <h2 className={css.h}>成为分销商</h2>
      <Meta>
        按 <b>{discountText(me.discount_bp)}</b> 用余额批量开订阅，卖给你的客户；每天最多开 <b>{me.daily_limit}</b> 份。人工审核，通过后就能用。
      </Meta>
      {app?.status === 'rejected' && (
        <p className={css.warn} role="status">
          上次的申请没有通过{app.reject_reason ? `：${app.reject_reason}。` : '。'}可以改改再提交。
        </p>
      )}
      <div className={css.form}>
        <Input label="联系方式" hint="Telegram、微信或邮箱，审核时联系你" value={contact} maxLength={100} onChange={(e) => setContact(e.target.value)} error={errors.contact} />
        <TextArea label="在哪里卖（选填）" hint="发卡网、群、店铺，最多 500 字" rows={3} value={channel} maxLength={500} onChange={(e) => setChannel(e.target.value)} error={errors.channel} />
        <Input label="预计每月卖多少（选填）" value={volume} maxLength={100} onChange={(e) => setVolume(e.target.value)} error={errors.expected_volume} />
      </div>
      {errors.form && (
        <p className={css.error} role="alert">
          {errors.form}
        </p>
      )}
      <Btn tone="hot" full busy={apply.isPending} onClick={submit} className={css.submit}>
        提交申请
      </Btn>
    </section>
  )
}

// ---------------------------------------------------------------------------
// 分销商的中心
// ---------------------------------------------------------------------------
const STATE_FILTERS: readonly { value: ResellerState | ''; label: string }[] = [
  { value: '', label: '全部' },
  { value: 'pending', label: '待激活' },
  { value: 'live', label: '使用中' },
  { value: 'expired', label: '已过期' },
  { value: 'ended', label: '已停用' },
]

function Center({ me }: { me: ResellerMe }) {
  const active = me.status === 'active'
  const [sheet, setSheet] = useState<'open' | 'links' | 'brand' | 'all' | null>(null)
  const [filter, setFilter] = useState<ListFilter>({ state: '', q: '', offset: 0 })
  const [search, setSearch] = useState('')
  const [sel, setSel] = useState<Selection>(NO_SELECTION)
  const [renewIds, setRenewIds] = useState<string[] | null>(null)
  const [exporting, setExporting] = useState<ExportSource | null>(null)
  const list = useResellerList(filter, true)
  const choices = usePlanChoices(true)
  const oneTime = new Set((choices.data ?? []).filter((c) => c.kind === 'one_time').map((c) => c.id))
  const total = me.counts.pending + me.counts.live + me.counts.expired + me.counts.ended

  const listTotal = list.data?.total ?? 0
  const picked = pickedCount(sel, listTotal)
  // 续费只对逐份勾的、能续的；全选是给导出用的（一次续最多 200 份，跨页全选容易超）
  const pickedRenew = sel.all ? [] : [...sel.picked].filter(([, ok]) => ok).map(([id]) => id)
  const scope = { state: filter.state, q: filter.q }
  const exportPicked = (): ExportSource => (sel.all ? { kind: 'all', filter: scope, excluded: [...sel.excluded] } : { kind: 'picked', ids: [...sel.picked.keys()] })

  return (
    <div className={css.page}>
      {!active && (
        <p className={css.warn} role="status">
          你的分销资格已暂停：只能查看，不能开、续、换链接、销毁。已卖出的订阅照常能用，有疑问请联系客服。
        </p>
      )}
      {active && !me.enabled && (
        <p className={css.warn} role="status">
          分销暂未开放：暂时不能开新订阅和续费，换链接、销毁照常。
        </p>
      )}

      <section className={css.over} aria-label="分销总览">
        <div>
          <div className={css.lbl}>余额</div>
          <BigNumber size="md" prefix="¥" value={(me.balance / 100).toFixed(2)} className={css.amt} />
          <Meta size="sm" className={css.meta}>
            开、续都从余额扣，<a href="#/wallet">去充值</a>
          </Meta>
        </div>
        <div className={css.acts}>
          <Btn tone="hot" disabled={!active || !me.enabled} onClick={() => setSheet('open')}>
            批量开订阅
          </Btn>
          <Btn tone="soft" disabled={!active || !me.enabled} onClick={() => setSheet('links')}>
            按链接续费
          </Btn>
        </div>
        <dl className={css.stats}>
          <div>
            <dt>你的折扣</dt>
            <dd>{discountText(me.discount_bp)}</dd>
          </div>
          <div>
            <dt>每天最多开</dt>
            <dd>
              <Num>{me.daily_limit}</Num> 份
            </dd>
          </div>
          <div>
            <dt>使用中 / 待激活</dt>
            <dd>
              <Num>{me.counts.live}</Num> / <Num>{me.counts.pending}</Num>
            </dd>
          </div>
          <div>
            <dt>已过期 / 已停用</dt>
            <dd>
              <Num>{me.counts.expired}</Num> / <Num>{me.counts.ended}</Num>
            </dd>
          </div>
        </dl>
      </section>

      <AccountsBanner unlinked={me.counts.unlinked} active={active} />
      <StatsPanel />

      <Rows className={css.brandRows}>
        <Row icon="edit" title="品牌名" sub="客户 App 里显示的订阅名；不填就用套餐名" value={me.brand_name || '用套餐名'} onClick={() => setSheet('brand')} />
      </Rows>

      <SectionTitle
        className={css.listHead}
        aside={
          <span className={css.headActs}>
            {listTotal > 0 && (
              <Btn size="sm" tone="soft" onClick={() => setSheet('all')}>
                查看全部链接
              </Btn>
            )}
            {listTotal > 0 && (
              <Btn size="sm" tone="soft" onClick={() => setSel(sel.all || picked > 0 ? NO_SELECTION : { all: true, excluded: new Set() })}>
                {sel.all ? '取消全选' : picked > 0 ? '取消选择' : `全选 ${listTotal} 份`}
              </Btn>
            )}
            {picked > 0 && (
              <Btn size="sm" tone="soft" onClick={() => setExporting(exportPicked())}>
                导出选中的 {picked} 份
              </Btn>
            )}
            {pickedRenew.length > 0 && active && me.enabled && (
              <Btn size="sm" onClick={() => setRenewIds(pickedRenew)}>
                续费选中的 {pickedRenew.length} 份
              </Btn>
            )}
            {picked === 0 && !sel.all && listTotal > 0 && (
              <Btn size="sm" tone="soft" onClick={() => setExporting({ kind: 'filter', filter: scope })}>
                {filter.state || filter.q ? '导出当前筛选' : '导出全部'}
              </Btn>
            )}
          </span>
        }
      >
        我卖出的订阅
      </SectionTitle>
      <div className={css.tools}>
        <Segmented
          size="sm"
          label="状态"
          value={filter.state}
          onChange={(state) => {
            setFilter({ ...filter, state, offset: 0 })
            setSel(NO_SELECTION)
          }}
          options={STATE_FILTERS}
        />
        <form
          className={css.search}
          role="search"
          onSubmit={(e) => {
            e.preventDefault()
            setFilter({ ...filter, q: search.trim(), offset: 0 })
            setSel(NO_SELECTION)
          }}
        >
          <Input size="sm" aria-label="按备注、账号或链接搜索" placeholder="备注、账号或链接" value={search} onChange={(e) => setSearch(e.target.value)} />
        </form>
      </div>

      {list.isError ? (
        <LoadError error={list.error} what="订阅列表" onRetry={() => void list.refetch()} />
      ) : list.isPending ? (
        <Skeleton height={240} radius="var(--radius-lg)" />
      ) : list.data.items.length === 0 ? (
        <Empty
          title={total === 0 ? '还没有开过订阅' : '没有符合条件的订阅'}
          description={total === 0 ? '点「批量开订阅」一次开好几份，链接复制给客户就能用。' : undefined}
        />
      ) : (
        <>
          {sel.all && (
            <div className={css.allTip} role="status">
              <Meta size="sm">
                已全选{filter.state || filter.q ? '当前筛选的' : ''} <b>{listTotal}</b> 份（含其他页）；点掉勾选框的那几份不导出，已排除 <b>{sel.excluded.size}</b> 份。
              </Meta>
            </div>
          )}
          <ul className={css.list}>
            {list.data.items.map((item) => (
              <ItemRow
                key={item.id}
                item={item}
                can={active ? itemActions(item, oneTime) : { renew: false, rotate: false, destroy: false }}
                renewable={me.enabled}
                picked={isPicked(sel, item.id)}
                onPick={(renewable) => setSel(togglePick(sel, item.id, renewable))}
                onRenew={() => setRenewIds([item.id])}
              />
            ))}
          </ul>
          <Pager total={list.data.total} limit={PAGE_SIZE} offset={filter.offset} onChange={(offset) => setFilter({ ...filter, offset })} />
        </>
      )}

      <OpenSheet open={sheet === 'open'} onClose={() => setSheet(null)} me={me} onOpened={(ids, sum) => setExporting({ kind: 'batch', ids, total: sum })} />
      <ExportSheet source={exporting} onClose={() => setExporting(null)} />
      <LinksSheet open={sheet === 'links'} onClose={() => setSheet(null)} />
      <AllLinksSheet open={sheet === 'all'} onClose={() => setSheet(null)} filter={scope} />
      <BrandSheet open={sheet === 'brand'} onClose={() => setSheet(null)} current={me.brand_name} />
      <RenewSheet
        ids={renewIds}
        onClose={() => setRenewIds(null)}
        onDone={() => {
          setRenewIds(null)
          setSel(NO_SELECTION)
        }}
      />
    </div>
  )
}

// ---------------------------------------------------------------------------
// 列表一格（网格小卡）：状态、备注或套餐、到期、流量、挂靠账号（点一下复制）；动作：复制链接、用量（弹层）、续费、换链接、销毁。
// 完整链接在「查看全部链接」弹层里看
// ---------------------------------------------------------------------------
function ItemRow({
  item,
  can,
  renewable,
  picked,
  onPick,
  onRenew,
}: {
  item: ResellerItem
  can: { renew: boolean; rotate: boolean; destroy: boolean }
  renewable: boolean
  picked: boolean
  onPick: (renewable: boolean) => void
  onRenew: () => void
}) {
  const toast = useToast()
  const [usage, setUsage] = useState(false)
  const [rotating, setRotating] = useState(false)
  const [destroying, setDestroying] = useState(false)
  const title = item.label || item.plan_name
  const end = item.state === 'pending' ? '首次使用起算' : item.period_end ? `到 ${formatDate(item.period_end)}` : '永久有效'

  async function copy(text: string, done: string) {
    if (await copyText(text)) toast(done)
    else toast('复制失败，请手动选中复制', 'danger')
  }

  return (
    <li className={css.item}>
      <div className={css.itemHead}>
        <Checkbox aria-label={`选中「${title}」`} checked={picked} onChange={() => onPick(can.renew && renewable)} />
        <Tag tone={STATE_TONE[item.state]}>{STATE_TEXT[item.state]}</Tag>
        <b className={css.itemName} title={title}>
          {title}
        </b>
      </div>
      <Meta size="sm" className={css.itemMeta}>
        {item.label && <>{item.plan_name} · </>}
        {end} · {trafficText(item)}
      </Meta>
      <div className={css.account}>
        {item.account_email ? (
          <button type="button" className={css.accountBtn} title="点一下复制账号；密码和账号一样" onClick={() => void copy(item.account_email, '账号已复制，密码和账号一样')}>
            {item.account_email}
          </button>
        ) : (
          <span className={css.noAccount}>还没有客户账号</span>
        )}
      </div>
      <div className={css.itemActs}>
        {item.link && (
          <button type="button" className={css.textBtn} onClick={() => void copy(item.link, '链接已复制')} aria-label={`复制「${title}」的链接`}>
            复制链接
          </button>
        )}
        <button type="button" className={css.textBtn} onClick={() => setUsage(true)}>
          用量
        </button>
        {can.renew && renewable && (
          <button type="button" className={css.textBtn} onClick={onRenew}>
            续费
          </button>
        )}
        {can.rotate && (
          <button type="button" className={css.textBtn} onClick={() => setRotating(true)}>
            换链接
          </button>
        )}
        {can.destroy && (
          <button type="button" className={`${css.textBtn} ${css.danger}`} onClick={() => setDestroying(true)}>
            销毁
          </button>
        )}
      </div>
      <Sheet open={usage} onClose={() => setUsage(false)} title={`「${title}」的用量`}>
        {usage && <Usage id={item.id} />}
      </Sheet>
      <RotateSheet item={rotating ? item : null} onClose={() => setRotating(false)} />
      <DestroyConfirm item={destroying ? item : null} onClose={() => setDestroying(false)} />
    </li>
  )
}

function Usage({ id }: { id: string }) {
  const usage = useUsageDigest(id)
  if (usage.isError) return <LoadError error={usage.error} what="用量" onRetry={() => void usage.refetch()} />
  if (usage.isPending) return <Skeleton height={60} />
  const u = usage.data
  const pulls = u.days.reduce((n, d) => n + d.count, 0)
  return (
    <dl className={css.usage}>
      <div>
        <dt>在线设备</dt>
        <dd>
          {u.online ?? '—'} / {u.limit ?? '不限'}
        </dd>
      </div>
      <div>
        <dt>第一次用</dt>
        <dd>{u.first_use ? formatDate(u.first_use) : '还没用过'}</dd>
      </div>
      <div>
        <dt>最近更新</dt>
        <dd>{u.last_pull ? formatDate(u.last_pull) : '—'}</dd>
      </div>
      <div>
        <dt>近 30 天</dt>
        <dd>
          {u.days.length} 天有更新，共 {pulls} 次
        </dd>
      </div>
    </dl>
  )
}

// ---------------------------------------------------------------------------
// 弹层：批量开、按链接续费、续费勾选的、品牌名、换链接；销毁走长按确认
// ---------------------------------------------------------------------------
function OpenSheet({ open, onClose, me, onOpened }: { open: boolean; onClose: () => void; me: ResellerMe; onOpened: (ids: string[], total: number) => void }) {
  const plans = usePlans()
  const mutation = useOpen()
  const key = useIntentKey()
  const [priceId, setPriceId] = useState('')
  const [count, setCount] = useState('1')
  const [labels, setLabels] = useState('')
  const [errors, setErrors] = useState<{ price?: string; count?: string; labels?: string; form?: string }>({})
  const choices = (plans.data ?? [])
    .filter((p) => p.allow_new_purchase)
    .flatMap((p) => p.prices.map((pr) => ({ plan: p, price: pr })))
  const chosen = choices.find((c) => c.price.id === priceId)
  const parsed = parseOpen(count, labels)
  const unit = chosen ? resellerUnitPrice(chosen.price.unit_amount, me.discount_bp) : null
  const sum = unit !== null && 'count' in parsed ? unit * parsed.count : null

  function close() {
    setErrors({})
    onClose()
  }

  function submit() {
    if (!chosen) return setErrors({ price: '先选套餐和时长' })
    if ('error' in parsed) return setErrors(parsed.error)
    setErrors({})
    const body = { plan_id: chosen.plan.id, price_id: chosen.price.id, count: parsed.count, labels: parsed.labels }
    mutation.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          setCount('1')
          setLabels('')
          close()
          onOpened(r.subscription_ids, r.total)
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          const f = (e as { fields?: Record<string, string> }).fields
          setErrors({ count: f?.count, labels: f?.labels, price: f?.price_id, form: f && Object.keys(f).length > 0 ? undefined : e.message || '没开成，请稍后再试' })
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="批量开订阅"
      size={480}
      dismissible={!mutation.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={mutation.isPending} onClick={submit}>
            {sum !== null ? `开通，扣 ${formatMoney(sum)}` : '开通'}
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <div role="radiogroup" aria-label="套餐和时长" className={css.choices}>
          {plans.isPending && <Skeleton height={50} />}
          {choices.map(({ plan, price }) => (
            <label key={price.id} className={css.choice}>
              <input type="radio" name="reseller-price" checked={priceId === price.id} onChange={() => setPriceId(price.id)} />
              <span>
                <b>{plan.name}</b> · {periodLabel(price.billing_interval, price.interval_count)}
              </span>
              <span className={css.price}>
                <Num>{formatMoney(resellerUnitPrice(price.unit_amount, me.discount_bp))}</Num>
                {me.discount_bp > 0 && <s>{formatMoney(price.unit_amount)}</s>}
              </span>
            </label>
          ))}
          {errors.price && (
            <p className={css.error} role="alert">
              {errors.price}
            </p>
          )}
        </div>
        <Input label="开几份" inputMode="numeric" hint={`一次 1–${BATCH_MAX} 份，每天最多 ${me.daily_limit} 份`} value={count} onChange={(e) => setCount(e.target.value)} error={errors.count} />
        <TextArea
          label="备注（选填）"
          hint="每行一个，按顺序给每一份，常写客户的订单号；最多 16 个字"
          rows={4}
          value={labels}
          onChange={(e) => setLabels(e.target.value)}
          error={errors.labels}
        />
        <Meta size="sm">
          余额 <b>{formatMoney(me.balance)}</b>。开好的订阅在客户第一次用之前是「待激活」，到期日从那时起算。
        </Meta>
        {errors.form && (
          <p className={css.error} role="alert">
            {errors.form}
          </p>
        )}
      </div>
    </Sheet>
  )
}

function LinksSheet({ open, onClose }: { open: boolean; onClose: () => void }) {
  const toast = useToast()
  const renew = useRenew()
  const key = useIntentKey()
  const [text, setText] = useState('')
  const [error, setError] = useState<string | null>(null)

  function close() {
    setError(null)
    onClose()
  }

  function submit() {
    const parsed = parseLinks(text)
    if ('error' in parsed) return setError(parsed.error)
    setError(null)
    const body = { subscription_ids: [], links: parsed.links, price_id: null }
    renew.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          toast(`已续 ${r.count} 份，扣了 ${formatMoney(r.total)}`)
          setText('')
          close()
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          const f = (e as { fields?: Record<string, string> }).fields
          setError(f?.links ?? f?.subscription_ids ?? (e.message || '没续成，请稍后再试'))
        },
      },
    )
  }

  return (
    <Sheet
      open={open}
      onClose={close}
      title="按链接续费"
      size={480}
      dismissible={!renew.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={renew.isPending} onClick={submit}>
            续费
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <TextArea
          label="链接"
          hint="每行一条，最多 500 条；每份按原来买的时长续，从余额扣。有一条认不出来就整批不续、不扣钱。"
          rows={6}
          value={text}
          onChange={(e) => setText(e.target.value)}
          error={error ?? undefined}
        />
      </div>
    </Sheet>
  )
}

function RenewSheet({ ids, onClose, onDone }: { ids: string[] | null; onClose: () => void; onDone: () => void }) {
  const toast = useToast()
  const renew = useRenew()
  const key = useIntentKey()
  const [error, setError] = useState<string | null>(null)

  function close() {
    setError(null)
    onClose()
  }

  function submit() {
    if (!ids) return
    const body = { subscription_ids: ids, links: [], price_id: null }
    renew.mutate(
      { body, key: key.keyFor(body) },
      {
        onSuccess: (r) => {
          key.reset()
          toast(`已续 ${r.count} 份，扣了 ${formatMoney(r.total)}`)
          setError(null)
          onDone()
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          setError(e.message || '没续成，请稍后再试')
        },
      },
    )
  }

  return (
    <Sheet
      open={ids !== null}
      onClose={close}
      title={ids && ids.length > 1 ? `续费 ${ids.length} 份` : '续费这一份'}
      dismissible={!renew.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={close}>
            再想想
          </Btn>
          <Btn tone="hot" busy={renew.isPending} onClick={submit}>
            续费
          </Btn>
        </>
      }
    >
      <p className={css.p}>每份按原来买的时长续，按你的折扣从余额扣。还没被用过的，接在原到期日后面。</p>
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </Sheet>
  )
}

function BrandSheet({ open, onClose, current }: { open: boolean; onClose: () => void; current: string }) {
  const toast = useToast()
  const setBrand = useSetBrand()
  const [value, setValue] = useState(current)
  const [error, setError] = useState<string | null>(null)
  // 每次打开从当前值开始
  const [wasOpen, setWasOpen] = useState(open)
  if (open !== wasOpen) {
    setWasOpen(open)
    if (open) {
      setValue(current)
      setError(null)
    }
  }

  function submit() {
    setBrand.mutate(value.trim(), {
      onSuccess: () => {
        toast(value.trim() ? '品牌名已保存' : '已改回用套餐名')
        onClose()
      },
      onError: (e) => setError((e as { fields?: Record<string, string> }).fields?.brand_name ?? (e.message || '没保存成，请稍后再试')),
    })
  }

  return (
    <Sheet
      open={open}
      onClose={onClose}
      title="品牌名"
      dismissible={!setBrand.isPending}
      actions={
        <>
          <Btn tone="soft" onClick={onClose}>
            取消
          </Btn>
          <Btn busy={setBrand.isPending} onClick={submit}>
            保存
          </Btn>
        </>
      }
    >
      <div className={css.form}>
        <Input
          label="客户 App 里显示的名字"
          hint={`最多 ${BRAND_MAX} 个字；留空就用套餐名。客户下次更新时生效。`}
          value={value}
          maxLength={BRAND_MAX}
          onChange={(e) => setValue(e.target.value)}
          error={error ?? undefined}
        />
      </div>
    </Sheet>
  )
}

function RotateSheet({ item, onClose }: { item: ResellerItem | null; onClose: () => void }) {
  const toast = useToast()
  const rotate = useRotate()
  const key = useIntentKey()
  const [fresh, setFresh] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)

  function close() {
    setFresh(null)
    setError(null)
    onClose()
  }

  function go() {
    if (!item) return
    rotate.mutate(
      { id: item.id, key: key.keyFor(item.id) },
      {
        onSuccess: (r) => {
          key.reset()
          setFresh(r.link)
        },
        onError: (e) => {
          if (endsIntent(e)) key.reset()
          setError(e.message || '没换成，请稍后再试')
        },
      },
    )
  }

  async function copy() {
    if (fresh && (await copyText(fresh))) toast('新链接已复制')
    else toast('复制失败，请手动选中复制', 'danger')
  }

  return (
    <Sheet
      open={item !== null}
      onClose={close}
      title={fresh ? '已换新链接' : '换一个新链接？'}
      dismissible={!rotate.isPending}
      actions={
        fresh ? (
          <Btn tone="hot" onClick={() => void copy()}>
            复制新链接
          </Btn>
        ) : (
          <>
            <Btn tone="soft" onClick={close}>
              不换了
            </Btn>
            <Btn tone="danger" busy={rotate.isPending} onClick={go}>
              换新链接
            </Btn>
          </>
        )
      }
    >
      {fresh ? (
        <code className={css.link}>{fresh}</code>
      ) : (
        item && (
          <p className={css.p}>
            「{item.label || item.plan_name}」的旧链接（{linkTail(item.link)}）马上失效，客户要重新添加新链接。到期日和流量不变。
          </p>
        )
      )}
      {error && (
        <p className={css.error} role="alert">
          {error}
        </p>
      )}
    </Sheet>
  )
}

/** 销毁：打开时先预估按哪种规则退、退多少，再长按确认 */
function DestroyConfirm({ item, onClose }: { item: ResellerItem | null; onClose: () => void }) {
  const toast = useToast()
  const preview = useDestroyPreview(item?.id ?? null)
  const destroy = useDestroy()
  const key = useIntentKey()
  const consequence = preview.isError
    ? `预估没拿到：${preview.error.message}`
    : preview.data
      ? destroyConsequence(preview.data)
      : '正在预估能退多少…'

  return (
    <DangerConfirm
      open={item !== null}
      onClose={onClose}
      title={`销毁「${item ? item.label || item.plan_name : ''}」`}
      consequence={consequence}
      keeps="已扣的钱按上面的规则退回余额，订单记录照留。"
      risks={preview.data ? [] : undefined}
      confirmLabel="按住销毁"
      confirmAgainLabel="再点一次确认销毁"
      onConfirm={async () => {
        if (!item) return
        try {
          const r = await destroy.mutateAsync({ id: item.id, key: key.keyFor(item.id) })
          key.reset()
          toast(r.refund > 0 ? `已销毁，退回 ${formatMoney(r.refund)} 到余额` : '已销毁')
          onClose()
        } catch (e) {
          if (endsIntent(e)) key.reset()
          throw e
        }
      }}
    />
  )
}
