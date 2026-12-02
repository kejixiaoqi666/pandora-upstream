import { useState } from 'react'
import { failureText } from '../../../core/error-ref'
import { formatMoney } from '../../../core/format'
import { href } from '../../../core/router'
import { useApi } from '../../../shell/runtime'
import { Checkbox, ConfirmModal, Input, Pager, QueryView, Select, Segmented, Tag, useToast } from '../../../ui'
import { BigNumber, Btn, Hero, Meta, Note, Num, SectionTitle } from '../../kit'
import { copyText } from '../common/clients'
import { endsIntent, useIntentKey } from '../common/intent'
import { formatDate } from '../common/traffic'
import { fetchAll, useOwnedPlans, LIST_PAGE, useDestroy, useInvalidateReseller, useResellerList, useRotate, type Item, type ResellerMe } from './api'
import { exportItems } from './exportFiles'
import { discountText, STATE_VIEW, trafficText, type ItemState } from './model'
import { BrandSheet, OpenSheet, RenewSheet, type RenewTarget } from './Sheets'
import { UsageDrawer } from './UsageDrawer'
import css from './Reseller.module.css'

type StateFilter = ItemState | ''

const STATE_OPTIONS: ReadonlyArray<{ value: StateFilter; label: string }> = [
  { value: '', label: '全部' },
  { value: 'pending', label: '待激活' },
  { value: 'live', label: '在用' },
  { value: 'expired', label: '已到期' },
  { value: 'ended', label: '已停用' },
]

export function Center({ me }: { me: ResellerMe }) {
  const api = useApi()
  const toast = useToast()
  // 换链接、销毁只看有没有被暂停；开、续还要总开关开着（后端同口径）
  const manage = me.status === 'active'
  const sell = manage && me.enabled
  const [q, setQ] = useState('')
  const [state, setState] = useState<StateFilter>('')
  const [offset, setOffset] = useState(0)
  const [kind, setKind] = useState('')
  const [plan, setPlan] = useState('')
  const [expiry, setExpiry] = useState('')
  const [usage, setUsage] = useState<Item | null>(null)
  const plans = useOwnedPlans()
  const filters = { q, state, kind, plan_id: plan, expiry }
  const list = useResellerList({ ...filters, offset }, true)
  const [picked, setPicked] = useState<ReadonlyMap<string, Item>>(new Map())
  const [opening, setOpening] = useState(false)
  const [renewing, setRenewing] = useState<RenewTarget | null>(null)
  const [branding, setBranding] = useState(false)
  const [destroying, setDestroying] = useState<Item | null>(null)
  const [rotating, setRotating] = useState<Item | null>(null)
  const [exporting, setExporting] = useState(false)

  const filterBy = (next: { q?: string; state?: StateFilter }) => {
    if (next.q !== undefined) setQ(next.q)
    if (next.state !== undefined) setState(next.state)
    setOffset(0)
  }

  const togglePick = (it: Item) =>
    setPicked((prev) => {
      const next = new Map(prev)
      if (next.has(it.id)) next.delete(it.id)
      else next.set(it.id, it)
      return next
    })

  const exportFiltered = async (kind: 'txt' | 'csv') => {
    setExporting(true)
    try {
      const all = await fetchAll(api, filters)
      if (!exportItems(all, kind)) toast('这些份里没有能用的链接')
    } catch (e) {
      toast(failureText(e, '导出失败，请稍后重试'))
    } finally {
      setExporting(false)
    }
  }

  const counts = me.counts
  return (
    <div className={css.page}>
      {me.status === 'suspended' && (
        <Note tag="已暂停" tagTone="danger">
          你的分销资格已暂停：只能查看，不能开、续、换链接或销毁；已经卖出去的照常能用。有疑问请找客服。
        </Note>
      )}
      {me.status === 'active' && !me.enabled && (
        <Note tag="暂停开放">分销暂时关闭了：现在不能开新的或续费，已经卖出去的照常能用。</Note>
      )}

      <Hero as="section" aria-label="分销总览">
        <div className={css.heroTop}>
          <div>
            <div className={css.lbl}>可用余额</div>
            <BigNumber size="lg" prefix="¥" value={formatMoney(me.balance).replace(/^¥/, '')} />
          </div>
          <dl className={css.counts}>
            {(['pending', 'live', 'expired'] as const).map((k) => (
              <div key={k}>
                <dt>{STATE_VIEW[k].label}</dt>
                <dd>
                  <button type="button" className={css.countBtn} onClick={() => filterBy({ state: k })} aria-label={`只看${STATE_VIEW[k].label}的 ${counts[k]} 份`}>
                    <Num>{counts[k]}</Num>
                  </button>
                </dd>
              </div>
            ))}
          </dl>
        </div>
        <Meta size="sm">
          分销价：零售价<b>{discountText(me.discount_bp)}</b>，余额付款，不能用优惠码；每天最多新开 <b>{me.daily_limit}</b> 份。
          客户第一次在 App 里用链接时才开始计时。
        </Meta>
        <p className={css.selfTest}>注意：你自己在 App 里添加或更新这条链接，也算第一次使用，会马上开始计时；卖出去之前不要自己试。想先看看效果，单独开一份留着自己用。</p>
        <div className={css.acts}>
          <Btn tone="hot" grow disabled={!sell} onClick={() => setOpening(true)}>
            开一批
          </Btn>
          <Btn tone="soft" grow disabled={!sell} onClick={() => setRenewing({ kind: 'links' })}>
            按链接续费
          </Btn>
          <Btn tone="soft" grow href={href('/wallet')}>
            充值
          </Btn>
        </div>
      </Hero>

      <button type="button" className={css.brandRow} onClick={() => setBranding(true)}>
        <span>
          <b>品牌名</b>
          <small>客户 App 里显示的名字{me.brand_name ? '' : '；没设就显示套餐名'}</small>
        </span>
        <span className={css.brandVal}>{me.brand_name || '没设'}</span>
      </button>

      <SectionTitle
        aside={
          <span className={css.exportActs}>
            <Btn size="sm" tone="soft" busy={exporting} onClick={() => void exportFiltered('txt')}>
              导出链接
            </Btn>
            <Btn size="sm" tone="soft" busy={exporting} onClick={() => void exportFiltered('csv')}>
              导出表格
            </Btn>
          </span>
        }
      >
        卖出的每一份
      </SectionTitle>
      <div className={css.filters}>
        <Input aria-label="按备注、编号或链接搜索" placeholder="搜备注、编号末 8 位或完整编号，也可粘贴链接" value={q} onChange={(e) => filterBy({ q: e.target.value })} />
        <Select label="套餐类型" value={kind} onChange={(v) => { setKind(v.target.value); setPlan(''); setOffset(0) }} options={[{ value: '', label: '全部类型' }, { value: 'subscription', label: '按时间套餐' }, { value: 'one_time', label: '一次性套餐' }]} />
        <Select label="具体套餐" value={plan} onChange={(v) => { setPlan(v.target.value); setOffset(0) }} disabled={!plans.data} options={[{ value: '', label: '全部套餐' }, ...(plans.data ?? []).filter(p => !kind || p.kind === kind).map(p => ({ value: p.id, label: p.name }))]} />
        {plans.isError && <QueryView query={plans} empty={null}>{() => null}</QueryView>}
        <Select label="剩余有效期" value={expiry} onChange={(v) => { setExpiry(v.target.value); setOffset(0) }} options={[{ value: '', label: '全部期限' }, { value: '7', label: '7 天内到期' }, { value: '30', label: '30 天内到期' }, { value: 'permanent', label: '长期有效' }]} />
        <Segmented<StateFilter> size="sm" label="按状态筛选" value={state} onChange={(s) => filterBy({ state: s })} options={STATE_OPTIONS} />
      </div>

      {picked.size > 0 && (
        <div className={css.bulk} role="region" aria-label="批量操作">
          <span>已选 {picked.size} 份</span>
          <Btn size="sm" disabled={!sell} onClick={() => setRenewing({ kind: 'ids', items: [...picked.values()] })}>
            续费所选
          </Btn>
          <Btn size="sm" tone="soft" onClick={() => (exportItems([...picked.values()], 'txt') ? undefined : toast('所选的份里没有能用的链接'))}>
            导出所选链接
          </Btn>
          <Btn size="sm" tone="soft" onClick={() => setPicked(new Map())}>
            取消选择
          </Btn>
        </div>
      )}

      <QueryView query={list} rows={4} isEmpty={(d) => d.items.length === 0} empty={<p className={css.empty}>{q || state || kind || plan || expiry ? '没有符合的' : '还没有开过，点「开一批」开始'}</p>}>
        {(d) => (
          <>
            <ul className={css.list} aria-label="卖出的每一份">
              {d.items.map((it) => (
                <ItemRow
                  key={it.id}
                  item={it}
                  picked={picked.has(it.id)}
                  canRenew={sell}
                  canManage={manage}
                  onUsage={() => setUsage(it)}
                  onPick={() => togglePick(it)}
                  onRenew={() => setRenewing({ kind: 'ids', items: [it] })}
                  onRotate={() => setRotating(it)}
                  onDestroy={() => setDestroying(it)}
                />
              ))}
            </ul>
            {d.total > LIST_PAGE ? <Pager total={d.total} limit={LIST_PAGE} offset={offset} onChange={setOffset} /> : <p className={css.faint}>共 {d.total} 份</p>}
          </>
        )}
      </QueryView>

      {usage && <UsageDrawer key={usage.id} item={usage} onClose={() => setUsage(null)} />}
      <OpenSheet open={opening} me={me} onClose={() => setOpening(false)} />
      <RenewSheet
        target={renewing}
        onClose={() => setRenewing(null)}
        onDone={() => {
          setRenewing(null)
          setPicked(new Map())
        }}
      />
      <BrandSheet key={me.brand_name} open={branding} current={me.brand_name} onClose={() => setBranding(false)} />
      <DestroyDialog item={destroying} onClose={() => setDestroying(null)} />
      <RotateDialog item={rotating} onClose={() => setRotating(null)} />
    </div>
  )
}

function ItemRow({
  item,
  picked,
  canRenew,
  canManage,
  onUsage,
  onPick,
  onRenew,
  onRotate,
  onDestroy,
}: {
  item: Item
  picked: boolean
  canRenew: boolean
  canManage: boolean
  onUsage: () => void
  onPick: () => void
  onRenew: () => void
  onRotate: () => void
  onDestroy: () => void
}) {
  const toast = useToast()
  const view = STATE_VIEW[item.state]
  const when =
    item.state === 'pending' ? '还没开始计时' : !item.period_end ? '长期有效' : item.state === 'live' ? `${formatDate(item.period_end)} 到期` : `已于 ${formatDate(item.period_end)} 到期`
  const usable = item.state !== 'ended'
  return (
    <li className={css.item} data-picked={picked || undefined}>
      <Checkbox aria-label={`选择 ${item.label || '这一份'}`} checked={picked} onChange={onPick} />
      <div className={css.itemMain}>
        <div className={css.itemHead}>
          <b className={css.itemName}>{item.label || '没有备注'}</b>
          <Tag tone={view.tone}>{view.label}</Tag>
          <button type="button" className={css.textBtn} onClick={onUsage}>使用摘要</button>
        </div>
        <div className={css.itemSub} title={view.hint || undefined}>
          编号 {item.id.slice(-8)} · {item.plan_name} · {when} · {trafficText(item.traffic_used, item.traffic_limit)}
        </div>
        {item.link ? (
          <div className={css.linkRow}>
            <code className={css.link}>{item.link}</code>
            <button
              type="button"
              className={css.textBtn}
              onClick={() => void copyText(item.link).then((ok) => toast(ok ? '已复制链接' : '复制失败，请长按链接手动复制'))}
            >
              复制
            </button>
          </div>
        ) : usable ? (
          <div className={css.itemSub}>链接暂时不可用：站点还没配好分销域名，请联系客服</div>
        ) : null}
      </div>
      {usable && (
        <div className={css.itemActs}>
          <Btn size="sm" tone="soft" disabled={!canRenew} onClick={onRenew}>
            续费
          </Btn>
          <Btn size="sm" tone="soft" disabled={!canManage} onClick={onRotate}>
            换链接
          </Btn>
          <Btn size="sm" tone="soft" disabled={!canManage} onClick={onDestroy}>
            销毁
          </Btn>
        </div>
      )}
    </li>
  )
}

function DestroyDialog({ item, onClose }: { item: Item | null; onClose: () => void }) {
  const toast = useToast()
  const destroy = useDestroy()
  const intent = useIntentKey()
  const invalidate = useInvalidateReseller()
  const onConfirm = async () => {
    if (!item) return
    try {
      const r = await destroy.mutateAsync({ id: item.id, key: intent.keyFor(['destroy', item.id]) })
      intent.reset()
      toast(r.refund > 0 ? `已销毁，退回余额 ${formatMoney(r.refund)}` : '已销毁，这一份已经没有可退的金额')
    } catch (e) {
      if (endsIntent(e)) intent.reset()
      toast(failureText(e, '销毁失败，请稍后重试'))
    } finally {
      void invalidate()
      onClose()
    }
  }
  return (
    <ConfirmModal
      open={item !== null}
      title={`销毁「${item?.label || '这一份'}」？`}
      body={
        item
          ? item.state === 'pending'
            ? '客户还没用过这一份：销毁后链接立刻失效，开通时付的钱全部退回余额。不能恢复。'
            : '销毁后链接立刻失效、正在用的客户会断开；按还没用完的时间退回余额（已到期的不退）。不能恢复。'
          : null
      }
      confirmLabel="销毁"
      tone="danger"
      onConfirm={onConfirm}
      onCancel={onClose}
    />
  )
}

function RotateDialog({ item, onClose }: { item: Item | null; onClose: () => void }) {
  const toast = useToast()
  const rotate = useRotate()
  const intent = useIntentKey()
  const invalidate = useInvalidateReseller()
  const onConfirm = async () => {
    if (!item) return
    try {
      const r = await rotate.mutateAsync({ id: item.id, key: intent.keyFor(['rotate', item.id]) })
      intent.reset()
      const copied = r.link ? await copyText(r.link) : false
      toast(copied ? '已换新链接并复制，发给客户重新添加' : '已换新链接，在列表里复制新链接发给客户')
    } catch (e) {
      if (endsIntent(e)) intent.reset()
      toast(failureText(e, '换链接失败，请稍后重试'))
    } finally {
      void invalidate()
      onClose()
    }
  }
  return (
    <ConfirmModal
      open={item !== null}
      title={`给「${item?.label || '这一份'}」换新链接？`}
      body="旧链接立刻失效（发卡网上已经发出去的旧链接也一样），客户要用新链接重新添加。到期时间与流量不变。"
      confirmLabel="换链接"
      onConfirm={onConfirm}
      onCancel={onClose}
    />
  )
}
